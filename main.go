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
	for _, addr := range []string{"127.0.0.1:1883", "127.0.0.1:1502", "127.0.0.1:1503", "127.0.0.1:14840", "127.0.0.1:9090", "127.0.0.1:9091", "127.0.0.1:18202"} {
		probe, err := net.Listen("tcp4", addr)
		if err != nil {
			return fmt.Errorf("demo internal port unavailable: %s: %w", addr, err)
		}
		probe.Close()
	}

	ctx, cancel := context.WithCancelCause(parent)
	var children sync.WaitGroup
	defer func() {
		cancel(nil)
		children.Wait()
	}()
	g := newGateway(origin)
	server := &http.Server{
		Handler: g, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	defer server.Close()
	// Liveness is available during slow simulator startup; readiness stays false.
	go g.monitor(ctx)
	go func() { cancel(server.Serve(listener)) }()

	// A failed child invalidates the whole demo; the platform restarts it.
	start := func(name string, env []string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append([]string{
			"PATH=" + os.Getenv("PATH"), "GOMAXPROCS=1", "HOME=/tmp",
			"PYTHONUNBUFFERED=1", "PYTHONDONTWRITEBYTECODE=1",
		}, env...)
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
	if err := start("pymodbus.simulator", nil,
		"--json_file", "devices/modbus.json", "--modbus_server", "plant", "--modbus_device", "plant",
		"--http_host", "127.0.0.1", "--http_port", "0", "--log", "warning"); err != nil {
		return err
	}
	if err := start("uaserver", nil, "--url", "opc.tcp://127.0.0.1:14840", "--xml", "devices/inspection.xml", "--populate", "--verbose", "ERROR"); err != nil {
		return err
	}
	for _, addr := range []string{"127.0.0.1:1883", "127.0.0.1:1502", "127.0.0.1:1503", "127.0.0.1:14840"} {
		if err := waitForListener(ctx, addr); err != nil {
			return err
		}
	}
	for _, name := range []string{"relay", "edge"} {
		env := []string{
			"COREC_API_SECRET=" + g.stations[name].secret, "DASHBOARD_ORIGIN=" + origin,
			"COREC_WEBHOOK_SECRET=" + g.stations["relay"].secret,
		}
		if err := start("corec", env, "-c", "configs/"+name+".yaml"); err != nil {
			return err
		}
	}
	if err := start("lora-sim", []string{"MQTT_BROKER=tcp://127.0.0.1:1883", "DEV_ID=warehouse-01"}); err != nil {
		return err
	}
	log.Printf("demo gateway on :%s (browser origin %s)", port, origin)
	<-ctx.Done()
	return context.Cause(ctx)
}

func waitForListener(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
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
