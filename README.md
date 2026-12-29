# CoreC-Demo

[![Container smoke test](https://github.com/CoreC-Dev/CoreC-Demo/actions/workflows/ci.yml/badge.svg)](https://github.com/CoreC-Dev/CoreC-Demo/actions/workflows/ci.yml)

为 [CoreC Dashboard](https://dash.liusy.eu.org) 提供两台可直连的只读演示站。一个容器运行两份真实的 [CoreC](https://github.com/CoreC-Dev/CoreC)、一个模拟 PLC、一个本地 MQTT Broker 和一个只读网关。不需要真实设备、外部 Broker、持久卷或预设 API 密钥。

```text
模拟 PLC ──Modbus TCP──► Factory Edge ──Mosquitto / MQTT──► Cloud Gateway
                              │                                 │
                          /edge/*                            /relay/*
                              └────────── 只读网关 :8080 ────────┘
                                             │ HTTPS / WSS（Northflank 终止 TLS）
                                       CoreC Dashboard
```

- **Factory Edge** 每秒读取 `plc/temperature`（约 20–30 °C）和 `plc/counter`（16 位递增计数器），发布至 `edge/plc/…`。
- **Cloud Gateway** 订阅 `edge/#`，保留原始测点和时间戳。温度超过 28 °C 时触发 `high-temp`，连续 3 秒未再触发后解除。汇聚站没有本地驱动，仍可查看两个实时测点。

## 在 Northflank 部署

使用 **Developer Sandbox** 内已有的项目，或[新建项目](https://app.northflank.com/s/account/projects/new)。检查[当前套餐](https://northflank.com/pricing)、项目额度和费用预览；Sandbox 需要有效付款方式。模板不创建项目、不切换套餐。若提示付费或资源不适用，请先停止，不要直接升级。

### 用模板创建服务

1. 在 Northflank 的 **Templates → New template → Code** 中粘贴 [northflank.json](https://raw.githubusercontent.com/CoreC-Dev/CoreC-Demo/main/northflank.json) 的整个内容。参见[官方模板说明](https://northflank.com/docs/v1/application/infrastructure-as-code/create-a-template)。
2. 将 `arguments.projectId` 改成已有项目的 **ID**，核对 `deploymentPlan` 是否属于该项目可用的免费规格。默认 `nf-compute-10` 是 0.1 vCPU / 256 MiB，不是免费承诺。保留端口和探针参数。确认目标是公开仓库 `CoreC-Dev/CoreC-Demo` 的 `main` 分支。
3. 保存并运行模板。它只创建一个 `corec-demo` Combined Service，已有同名服务会跳过。若账号未开放模板功能，直接使用下面的控制台步骤，**两种方式任选其一**。
4. 等待构建及就绪探针通过，在服务的 **Ports / Public DNS** 复制 HTTPS 地址。按下方命令验证，不需要暴露其他端口。

### 用控制台创建服务

[创建 Combined Service](https://app.northflank.com/s/project/create/service)，选择 `CoreC-Dev/CoreC-Demo` 的 `main` 分支。如需连接 GitHub，只授权这个仓库即可。按下表配置：

| 项目 | 设置 |
| --- | --- |
| 构建 | Dockerfile，路径 `/Dockerfile`，上下文 `/`，保留默认启动命令 |
| 资源 | Sandbox 允许的规格，**1 个副本**，不挂卷、不扩容 |
| 公共端口 | 仅 `8080`，协议 `HTTP`，使用 Northflank 分配的域名和 TLS |
| Liveness | HTTP GET `/healthz/live`，端口 `8080` |
| Readiness | HTTP GET `/healthz/ready`，端口 `8080` |
| 运行环境 | 官方 Dashboard 无需额外变量；其他前端可设置 `DASHBOARD_ORIGIN` |

每个副本都有自己的 PLC 状态，重启会重置计数和告警历史。Northflank Combined Service 可直接跟踪 `main` 自动构建部署，**不依赖 GHCR**。GitHub Actions 只负责独立验证，不替代 Northflank 授权，也不阻塞其自动部署。

## 验收与接入

用服务的实际 HTTPS 地址设置 `BASE`，不带尾部斜杠、路径或密钥。`/healthz/live` 仅代表网关存活；`/healthz/ready` 要求两个 CoreC 都就绪，且两端的温度和计数器均为良好、未陈旧样本。首次启动等几秒再检查。

```sh
curl -fsS "$BASE/healthz/ready"
curl -fsS "$BASE/edge/tags/snapshot"
curl -fsS "$BASE/relay/tags/snapshot"
```

如有 Go 工具链，在本仓库根目录可进一步核验两个实例的 WebSocket 样本值与时间戳是否相同，以及告警是否触发并恢复：

```sh
DEMO_URL="$BASE" go test -v -count=1 -run '^TestPipeline$' .
```

### Dashboard 手动联调

分别添加 `Factory Edge`（`$BASE/edge`）和 `Cloud Gateway`（`$BASE/relay`），地址中的 `$BASE` 换成实际服务地址，连接方式选 **直连**。当前 Dashboard 普通实例表单要求填写密钥，联调时只填公开占位文字 `demo-readonly`。**不要填任何真实密钥**。网关不依赖占位文字身份验证，也不会把浏览器的认证字段转发给 CoreC。

打开总览、实时测点，再切到 Cloud Gateway 的告警事件。普通实例页面仍有管理入口，但网关不提供管理能力。手动添加会保存在当前浏览器的个人实例列表中，测试建议用独立浏览器配置或隐私窗口。

本仓库仅部署后端，不改写 Dashboard 或 GitHub Pages。要让访客免填写、开页即见，应由 Dashboard 的 Pages 发布流程单独注入公开基地址，使用只读监控视图；不能把 CoreC 密钥、用户实例或默认演示数据写进普通发行包。

## 本地运行

```sh
docker build -t corec-demo .
docker run --rm --name corec-demo -p 127.0.0.1:8080:8080 corec-demo
```

另开终端，设置 `BASE=http://127.0.0.1:8080` 后执行上面的验收命令。使用本地 Dashboard 时，启动容器时加 `-e DASHBOARD_ORIGIN=http://localhost:5173`（以浏览器地址栏为准），运行验收测试时也设置相同变量。只支持单个 HTTPS Origin 或本地 HTTP Origin，不带路径和尾斜杠。HTTPS 页面应连接 HTTPS/WSS 服务。

## 代码与运行边界

| 文件 | 职责 |
| --- | --- |
| [Dockerfile](Dockerfile) | 下载并校验固定提交的 CoreC 源码，编译 `corec`、上游 [mock-plc](https://github.com/CoreC-Dev/CoreC/tree/main/demo/chained/mock-plc) 和网关，安装 Mosquitto，用非 root 用户运行。更新上游时同时更新提交及压缩包 SHA-256。 |
| [main.go](main.go) | 容器入口，启动并监管四个子进程、转发停止信号；任一子进程异常退出，整个服务退出，由平台重启。 |
| [gateway.go](gateway.go) | 只读路由、跨域、站点认证、限流、单向 WebSocket 转发和整链路就绪检查。 |
| [configs/edge.yaml](configs/edge.yaml) | Modbus 寄存器映射、采样周期和 MQTT 发布规则。新增动态点位还需模拟器提供相应寄存器。 |
| [configs/relay.yaml](configs/relay.yaml) | MQTT 订阅、告警条件与恢复窗口。 |
| [configs/mosquitto.conf](configs/mosquitto.conf) | 仅回环监听、无持久化的本地 Broker。 |
| [northflank.json](northflank.json) | Northflank 服务模板，包含代码源、构建、单副本、唯一公共端口和探针。 |
| [gateway_test.go](gateway_test.go) / [pipeline_test.go](pipeline_test.go) | 网关边界单测与真实容器端到端验收。 |
| [.github/workflows/ci.yml](.github/workflows/ci.yml) | `go vet`、竞态测试、镜像构建、资源受限的容器冒烟测试及正常停止检查。 |

**仅用于公开模拟数据。** Origin 校验不是访问授权。不要桥接生产 Broker、挂载真实配置或接入真实设备。`1502`、`1883`、`9090`、`9091` 仅绑定容器回环地址。每次启动分别生成两站内部密钥；不启用 MQTT 命令订阅。外部只开放以下接口，均相对于 `/edge` 或 `/relay`：

- GET：`/`、`/version`、`/healthz/live`、`/healthz/ready`、`/stats`、`/drivers`、`/transports`、`/rules`、`/tags/snapshot`、`/alerts`。驱动投影为不可写；告警历史仅保留最近 20 条。`/write/failed` 只在确认队列为空时返回空队列，不返回指令。
- WebSocket：`/tags/stream`、`/alerts/stream`、`/traffic`、`/memory`。兼容 Dashboard 的 `/logs` 仅发送网关自己生成的提示，不订阅或暴露 CoreC 日志。WS 必须来自配置的 Origin，支持 `corec.v1`。
- 网关拒绝写入、告警确认、配置、测试、诊断和其他未列出的请求。监控请求全局限流，连接数和单次会话时间有上限。运行时 `PORT` 默认 `8080`，自定义时必须同步修改服务端口及探针。
