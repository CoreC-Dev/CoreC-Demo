// CoreC-Demo supervises the isolated data pipeline and serves its read-only API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const defaultOrigin = "https://dash.liusy.eu.org"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func validOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(origin, "*?[]") || origin != u.Scheme+"://"+u.Host {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
}

func run(parent context.Context) error {
	origin := os.Getenv("DASHBOARD_ORIGIN")
	if origin == "" {
		origin = defaultOrigin
	}
	if !validOrigin(origin) {
		return errors.New("DASHBOARD_ORIGIN must be one HTTPS origin without a trailing slash, or HTTP localhost")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return errors.New("invalid PORT")
	}
	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return err
	}
	defer listener.Close()

	ctx, cancel := context.WithCancelCause(parent)
	var children sync.WaitGroup
	defer func() {
		cancel(nil)
		children.Wait()
	}()
	// A failed child invalidates this whole demo. Let the platform restart one
	// consistent pipeline rather than keeping a partially working service up.
	start := func(name string, env []string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "GOMAXPROCS=1"}, env...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 5 * time.Second
		if err := cmd.Start(); err != nil {
			return err
		}
		children.Go(func() {
			err := cmd.Wait()
			cancel(fmt.Errorf("%s %v exited unexpectedly: %v", name, args, err))
		})
		return nil
	}
	if err := start("mosquitto", nil, "-c", "configs/mosquitto.conf"); err != nil {
		return err
	}
	if err := start("mock-plc", []string{"MOCKPLC_HOST=127.0.0.1", "MOCKPLC_PORT=1502"}); err != nil {
		return err
	}
	for _, addr := range []string{"127.0.0.1:1883", "127.0.0.1:1502"} {
		if err := waitForListener(ctx, addr); err != nil {
			return err
		}
	}
	g := newGateway(origin)
	for _, name := range []string{"relay", "edge"} {
		env := []string{"COREC_API_SECRET=" + g.stations[name].secret, "DASHBOARD_ORIGIN=" + origin}
		if err := start("corec", env, "-c", "configs/"+name+".yaml"); err != nil {
			return err
		}
	}
	server := &http.Server{
		Handler: g, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go g.monitor(ctx)
	go func() { cancel(server.Serve(listener)) }()
	log.Printf("demo gateway on :%s (browser origin %s)", port, origin)
	<-ctx.Done()
	server.Close()
	return context.Cause(ctx)
}

func waitForListener(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", addr, context.Cause(ctx))
		case <-ticker.C:
		}
	}
}
