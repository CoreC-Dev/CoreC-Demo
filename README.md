# CoreC-Demo

[![Container smoke test](https://github.com/CoreC-Dev/CoreC-Demo/actions/workflows/ci.yml/badge.svg)](https://github.com/CoreC-Dev/CoreC-Demo/actions/workflows/ci.yml)

为 [CoreC Dashboard](https://dash.liusy.eu.org) 提供两台可直连的只读演示站。一个容器运行两份真实的 [CoreC](https://github.com/CoreC-Dev/CoreC)、现成设备模拟器、私有 Mosquitto 和只读网关；不需要真实设备、外部 Broker、持久卷或预设 API 密钥。

**设备模拟到协议层，而不是直接灌入 CoreC DataPoint。** 业务场景、点位、解析、计算、路由和告警尽量写在配置里，不维护额外的自编 PLC、OPC UA 或 MES 服务。

```text
CoreC 自带 mock-plc ─────Modbus TCP────┐
PyModbus JSON 模拟器 ────Modbus TCP────┼──► Factory Edge
asyncua XML 模拟器 ──────OPC UA────────┤       │
CoreC 自带 lora-sim ─原始 MQTT / JSONPath─┘    ├──私有 MQTT──► Cloud Gateway
                                             └──HTTP 批量──►      │
                                         /edge/*             /relay/*
                                             └──只读网关 :8080───┘
                                                     │ HTTPS / WSS
                                               CoreC Dashboard
```

只有网关公开。Northflank 终止 TLS；设备、Broker、CoreC API、接收 webhook 和模拟器管理端口都仅监听容器回环地址。

## 可以看什么

完整就绪后，**Factory Edge 有 83 点，Cloud Gateway 有 86 点**。这是点位身份数，不是互不相同的物理传感器数量：其中有同源过滤对照、派生指标和转发转换副本。

| 场景 / 来源 | Edge 点数 | 示例与实际行为 |
| --- | ---: | --- |
| 基础 PLC | 2 | 温度正弦变化、uint16 计数，复用上游 `mock-plc`。 |
| 过滤对照 | 1 | 同一温度配置 `deadband: 1.5`、`enforce-interval: 4s`；只留在 Edge，供比较原始/过滤更新频率。 |
| 工艺产线 | 12 | 线速、灌装温度/流量、电流、产量、配方编号、累计灌装量。 |
| 公辅 | 12 | 空压、供回水温、泵/风机功率、负温冷机、蒸汽压力、运行时长。 |
| 配电光储 | 12 | 电网功率、电压/电流/频率、光伏、负数充电功率、SOC、累计电量。 |
| 水处理 | 12 | 进出水 COD、流量、pH、溶氧、污泥液位、累计处理量。 |
| OPC UA 质检站 | 21 | 20 个固定身份/配方/标定/参考结果/历史样本值，真实覆盖 13 种类型；另有 1 个明确标注的原生动态正弦量。 |
| 无线环境 | 2 | 仓库温湿度。上游 `lora-sim` 发 `{dev_id,temp,hum,ts}`，由两个 JSONPath 解析器分别提取，保留设备时间戳。 |
| Edge 计算指标 | 9 | 温度余量、产能利用率、良品率、公辅功率、冷却温差、气压余量、COD 去除率、回用率、露点近似。 |

Relay 接收除过滤对照外的原始点；另接收仅经 HTTP 传输的 `plc/temperature_f`，并在 Relay 自己计算购电功率、售电功率和光伏占比 3 点，因此为 86 点。演示寄存器的电网功率范围为正，售电计算当前为零；不宣称演示了双向电网工况。

### 13 种类型不是只改标签

下面的节点由 XML 明确声明原生 OPC UA DataType 和对应 Value Variant。CoreC 经 OPC UA 读取，再经过真实 MQTT/HTTP 传输。所有标签的 driver 都是 `inspection`。

| CoreC 类型 | OPC UA 类型 | 标签 | 固定示例值 |
| --- | --- | --- | --- |
| bool | Boolean | `inspection_calibration_valid` | `true` |
| int8 | SByte | `inspection_brightness_trim` | `-8` |
| int16 | Int16 | `inspection_focus_offset_um` | `-120` |
| int32 | Int32 | `inspection_encoder_zero_offset` | `-125000` |
| int64 | Int64 | `inspection_sample_net_count_adjustment` | `-123456789012` |
| uint8 | Byte | `inspection_camera_count` | `2` |
| uint16 | UInt16 | `inspection_recipe_revision` | `3` |
| uint32 | UInt32 | `inspection_exposure_us` | `4500` |
| uint64 | UInt64 | `inspection_sample_total` | `1234567890123` |
| float32 | Float | `inspection_diameter_target_mm` | `28.25` |
| float64 | Double | `inspection_diameter_tolerance_mm` | `0.15` |
| string | String | `inspection_station_id` | `VISION-QC-01` |
| bytes | ByteString | `inspection_reference_frame_bytes` | 十六进制 `00ff80017fa55a00`；JSON 为 base64 `AP+AAX+lWgA=` |

64 位整数示例保持在 JavaScript 安全整数范围内；Go 测试按整数 token 校验，不统一转成 float64。Modbus 场景只展示其实际支持的 7 种类型，不用零寄存器或 float64 冒充其他类型。

### CoreC 配置能力

- **真实南向采集**：Modbus TCP、OPC UA polling，以及厂商原始 MQTT 报文的 JSONPath 解析；`default` 解析器只用于 CoreC 之间的转发。
- **门控采集**：真实 `line_running` coil 交替控制 `motor_current`；被抑制时电流可能是保留值、质量为 `uncertain`，不冒充新测量，也不作为就绪条件。
- **过滤、丢弃、计算**：过滤对照在 Edge 可见，`drop` 阻止其北向转发；计算在 CoreC 内执行，不在模拟器里预生成。
- **镜像与转换**：质检点镜像至 MQTT 和 HTTP；PLC 原始摄氏温度走 MQTT，重命名后的华氏副本只走 HTTP。HTTP 使用批量及 1s 刷新，避免尾包一直缓存。
- **告警**：低气压、PLC 高温、回水过暖、需量偏高、出水 COD 偏高、仓库湿度偏高；最近 3 秒没有新命中后解除。告警、值和时间戳可在 Dashboard 实时观察。

**边界要说明白：** PyModbus 的内置 random/increment action 在读取时推进，不是后台物理模型；48 点中 42 点使用内置动态 action，其余是合理的固定/保留值。OPC UA 的 20 个业务值固定不变，刷新的是采集时间，只有 `inspection_simulator_sine` 原生动态变化。各过程信号独立生成，不承诺物料/能量守恒。派生指标是最新缓存的定时表达式，不是原子采样、历史滚动平均或积分；露点只是示意近似。镜像的相同身份在 Relay 缓存合并，单张快照不能区分两条传输副本。

## 在 Northflank 部署

使用 **Developer Sandbox** 内已有的项目，或[新建项目](https://app.northflank.com/s/account/projects/new)。检查[当前套餐](https://northflank.com/pricing)、项目额度和费用预览；Sandbox 需要有效付款方式。模板不创建项目、不切换套餐。若提示付费或资源不适用，请先停止，不要直接升级。

### 用模板创建服务

1. 在 Northflank 的 **Templates → New template → Code** 中粘贴 [northflank.json](https://raw.githubusercontent.com/CoreC-Dev/CoreC-Demo/main/northflank.json) 的整个内容。参见[官方模板说明](https://northflank.com/docs/v1/application/infrastructure-as-code/create-a-template)。
2. 将 `arguments.projectId` 改成已有项目的 **ID**，核对 `deploymentPlan` 是否属于该项目可用的免费规格。默认 `nf-compute-10` 是 0.1 vCPU / 256 MiB，不是免费承诺。保留端口和探针参数。确认代码源为公开仓库 `CoreC-Dev/CoreC-Demo` 的 `main` 分支。
3. 保存并运行模板。它只创建一个 `corec-demo` Combined Service，已有同名服务会跳过。若账号未开放模板功能，直接使用下面的控制台步骤，**两种方式任选其一**。
4. 等待构建及就绪探针通过，在服务的 **Ports / Public DNS** 复制 HTTPS 地址，按下方命令验证；不要暴露其他端口。

### 用控制台创建服务

[创建 Combined Service](https://app.northflank.com/s/project/create/service)，选择 `CoreC-Dev/CoreC-Demo` 的 `main` 分支。如需连接 GitHub，只授权这个仓库即可。

| 项目 | 设置 |
| --- | --- |
| 构建 | Dockerfile，路径 `/Dockerfile`，上下文 `/`，保留默认启动命令 |
| 资源 | Sandbox 允许的规格，**1 个副本**，不挂卷、不扩容 |
| 公共端口 | 仅 `8080`，协议 `HTTP`，使用 Northflank 分配的域名和 TLS |
| Liveness | HTTP GET `/healthz/live`，端口 `8080` |
| Readiness | HTTP GET `/healthz/ready`，端口 `8080` |
| 运行环境 | 官方 Dashboard 无需额外变量；其他前端可设置 `DASHBOARD_ORIGIN` |

每个副本拥有自己的模拟器状态，重启会重置计数和告警历史。首次启动需要加载 OPC UA 地址空间，liveness 提前提供，readiness 等待数据完整。Combined Service 可跟踪 `main` 自动构建部署，**不依赖 GHCR**。GitHub Actions 是独立验证，不替代 Northflank 授权，也不阻塞其自动部署。本仓库不包含已上线服务地址。

## 验收与接入

用服务的实际 HTTPS 地址设置 `BASE`，不带尾部斜杠、路径或密钥：

```sh
curl -fsS "$BASE/healthz/ready"
curl -fsS "$BASE/edge/tags/snapshot"
curl -fsS "$BASE/relay/tags/snapshot"
```

`/healthz/live` 仅代表网关存活。`/healthz/ready` 检查两 CoreC 自身就绪、代表源的完整 driver/device/tag 身份、全部 13 类型的 good/非陈旧样本，以及 Relay 的 HTTP-only 华氏副本；样本还须有有效值及新鲜时间戳。它不是所有业务点的逐项质量报告，故意门控的电流允许 uncertain。

在本仓库根目录使用 Go 可执行完整验收：

```sh
DEMO_URL="$BASE" go test -v -count=1 -run '^TestPipeline$' .
```

测试等待初始就绪，核对 83/86 点库存、XML 静态值及实际 JSON 形状、非 UTF-8 bytes 和精确整数；对比两站 WebSocket 同值/同时间戳样本，验证 MQTT 原温度与 HTTP 转换副本、过滤隔离、传输计数增长和 `high-temp` 的触发/解除。还会验证真实驱动/传输详情、暂停状态、Prometheus 指标、两类失败队列、写入历史、诊断证据、配置摘要、备份列表及脱敏 YAML 的 GET/跨域预检。CI 额外读取设备的真实 Modbus 寄存器与 OPC UA DataType/Variant，并暂停、恢复 OPC UA 设备验证就绪探针。

### Dashboard 手动联调

分别添加 `Factory Edge`（`$BASE/edge`）和 `Cloud Gateway`（`$BASE/relay`），地址中的 `$BASE` 换成实际服务地址，连接方式选 **直连**。当前 Dashboard 普通实例表单要求填写密钥，联调时只填公开占位文字 `demo-readonly`。**不要填任何真实密钥**。网关不依赖占位文字身份验证，也不会把浏览器的认证字段转发给 CoreC。

打开实时测点，按 `plant` / `inspection` / `radio` / `derived` 或业务分组筛选；切到 Relay 查看 HTTP-only `temperature_f` 和告警事件。实际驱动详情、北向传输详情、诊断、拓扑和配置中心可读取当前后端数据；传输连接参数及 YAML 也可查看，凭据显示为 `REDACTED`。手动添加只保存在当前浏览器的个人实例列表，测试建议用独立浏览器配置或隐私窗口。

**查看不等于操作授权。** 网关不会执行写入、暂停、规则开关、告警确认、验证、保存、恢复或测试发送。本项目不修改 Dashboard；原界面的管理按钮仍可能显示，点击操作会被网关明确拒绝，不会静默等待或假装成功。`radio`、`derived` 和 Relay 转发点是数据来源，并非该站注册的物理驱动；其测点值可浏览，但若通过现有前端的“驱动详情”链接进入，会得到真实的“本机未注册该驱动”结果。网关不会为消除提示伪造“已连接驱动”状态。

配置读取来自正在运行的 CoreC，不使用静态示例冒充。`/configs/raw` 和 Dashboard 所用的 `?source=1` 均返回同一份**脱敏有效配置视图**，不提供原文编辑版本、ETag 或修改能力。与 CoreC 自身 raw API 一样，外部点表仍保留 `tags-file` 引用；完整点表见 [`configs/modbus-tags.yaml`](configs/modbus-tags.yaml) 和 [`configs/inspection.yaml`](configs/inspection.yaml)。备份列表读取真实后端，存在备份时读取所选备份并独立脱敏，不拿当前配置替代历史文件。

本仓库仅部署后端，不改写 Dashboard 或 GitHub Pages。访客免填写、开页即见的集成应由 Dashboard 的 Pages 发布流程单独注入公开基地址；不能把 CoreC 密钥、用户实例或默认演示数据写进普通发行包。

## 本地运行与修改点表

```sh
docker build -t corec-demo .
docker run --rm --name corec-demo --cpus=0.1 --memory=256m --memory-swap=256m \
  -p 127.0.0.1:8080:8080 corec-demo
```

另开终端，设置 `BASE=http://127.0.0.1:8080` 后执行验收命令。使用本地 Dashboard 时，启动容器时加 `-e DASHBOARD_ORIGIN=http://localhost:5173`，运行验收测试时也设置同一变量。只支持单个 HTTPS Origin 或本地 HTTP Origin，不带路径和尾斜杠；HTTPS 页面应连接 HTTPS/WSS 服务。

- 改 Modbus 业务点：同步修改 `devices/modbus.json` 和 `configs/modbus-tags.yaml`。点表注释说明寄存器偏移、大小端、内置 action 和 coil 映射。
- 改 OPC UA 类型/参考值：同步修改 `devices/inspection.xml` 和 `configs/inspection.yaml`。必须更改真实 Variant，单改 CoreC `type` 不会转换设备值。
- 改业务计算、路由、阈值：修改 `configs/edge.yaml` / `configs/relay.yaml`。增加 LoRa 字段通常增加一个 JSONPath ingress 配置，不生成 CoreC 格式设备报文。
- 现成 CLI 精确锁版在 `devices/requirements.txt`：`asyncua==3.0.1`、`pymodbus[simulator]==3.17.0`。PyModbus 旧 JSON datastore 已提示 v4 移除；OPC UA 内置动态节点的数字地址依赖当前发布版和 populate 顺序，升级时必须重跑线级验收。不要无条件升级依赖。

CI 按 **0.1 CPU / 256 MiB、无 swap** 运行最终镜像并记录资源峰值；以当前提交的绿色工作流为准，不以单个模拟器的裸机占用推断整栈预算。不为 Northflank 的套餐资格或免费额度作承诺。

## 仓库结构与运行边界

```text
CoreC-Demo/
├── main.go                  # 入口：监管 7 个子进程，异常退出使整栈重启
├── gateway.go               # 唯一公共边界：只读 HTTP/WS、限流、就绪
├── configuration.go         # 实际配置/历史备份的结构化脱敏
├── readonly.go              # 严格读取路由、查询、真实状态的只读投影
├── read_response.go         # Prometheus 文本与真实 404/503 语义
├── *_test.go                # 路由、脱敏、非空队列/历史、类型与就绪回归
├── pipeline_test.go         # 配置库存/类型校验和真实端到端验收
├── read_pipeline_test.go    # 在同一限额容器内验证其他页面的读取契约
├── configs/
│   ├── edge.yaml            # 南向连接、JSONPath、派生指标、路由
│   ├── relay.yaml           # MQTT/HTTP 接收、汇聚计算、告警
│   ├── modbus-tags.yaml     # 48 个业务寄存器/coil 点
│   ├── inspection.yaml      # 21 个 OPC UA 节点映射
│   └── mosquitto.conf       # 私有无持久化 Broker
├── devices/
│   ├── modbus.json          # 现成 PyModbus CLI 的设备数据与内置动作
│   ├── inspection.xml       # 现成 asyncua CLI 的原生类型地址空间
│   └── requirements.txt     # 两个 CLI 的精确版本
├── Dockerfile               # 固定 CoreC revision/checksum、编译上游示例和网关
├── northflank.json          # 单服务、单副本、唯一公共端口与探针
└── .github/workflows/ci.yml  # 单测、镜像、限额 E2E、类型、故障恢复、停止检查
```

没有新增 Go 模拟器目录；`main.go` 只负责拉起现成进程，业务主要在 `configs/` 与 `devices/`。CoreC 源码来自 Dockerfile 固定提交及校验和，不改动上游 CoreC 或 Dashboard。

**仅用于公开模拟数据。** Origin 校验不是访问授权。不要桥接生产 Broker、挂载真实配置或接入真实设备。每次启动分别生成两站内部密钥，不启用 MQTT 命令订阅。外部仅开放以下相对于 `/edge` 或 `/relay` 的接口：

- GET：`/`、`/version`、`/healthz/live`、`/healthz/ready`、`/stats`、`/drivers`、`/drivers/paused`、`/transports`、`/rules`、`/tags/snapshot`、`/tags/catalog`、`/alerts`、`/metrics`。实际物理驱动 `plc/filtered/plant/inspection` 可读详情及点表，六个固定传输可读详情。驱动列表、详情和统计中的写能力统一投影为不可写；不伪造状态、计数或不存在的驱动。
- 配置：`/configs`、`/configs/raw`（兼容严格单个 `source=1`）、`/configs/projection`、`/configs/audit`、`/configs/backups`，以及合法数值文件名对应的 `/configs/backups/{name}`。凭据、HTTP 请求头值和审计隐私字段结构化脱敏；不转发原始编辑/恢复凭证。解析、上游故障或超限返回真实失败，不退回原文。
- 写入只读记录：`/write/failed` 支持单个 `source=engine|ingress`，`/write/history` 支持受限目标/时间/数量筛选。保留真实行数、时间、状态、重试等信息，指令值与客户端地址脱敏；非空队列不会被伪装为空或当作 CoreC 不可用。
- 诊断：`/diagnostics/snapshot` 只提供 CoreC 已有的安全证据包，支持受限来源、时间、证据类型及数量查询；`/metrics` 是真实 Prometheus 文本，不是伪造 JSON。真正的资源不存在返回 404，CoreC 的就绪降级保留安全的组件状态与 503。
- WebSocket：`/tags/stream`、`/alerts/stream`、`/traffic`、`/memory`。兼容 Dashboard 的 `/logs` 只发送网关生成的提示，不暴露 CoreC 日志；这不证明内部日志为空或没有错误。WS 必须来自配置 Origin，支持 `corec.v1`。
- 测点快照/流支持空过滤，或 `driver=plc|filtered|plant|inspection|radio|derived` 中的一个值。其他读取接口按自身白名单校验查询、字段长度及数量，不接受重复、未知或任意 URL 参数。
- 所有 POST/PUT/PATCH/DELETE 均拒绝，覆盖写入、控制、配置应用/验证/持久化、备份创建/恢复、规则预览、连接/发送测试等。也不开放 pprof、任意文件和通用代理。监控请求全局限流，连接数及会话时间有上限。`PORT` 默认 `8080`，自定义时必须同步修改平台端口与探针。
