# sadno/v2lite1 轻量裁剪版记录

## 版本定位

- 镜像：`sadno/v2lite1:latest`
- Docker digest：`sha256:1af783872d8aa6221641af276c0a3b00a336d041c9685326e43f227e7dabc638`
- Docker created：
  - 原始时间：`2026-06-28T00:38:08.88182402-04:00`
  - 北京/上海时间：`2026-06-28 12:38:08 CST`
- Docker image size：`35,982,273 bytes`，约 `34.3 MiB`
- 二进制大小：`12,189,696 bytes`，约 `11.6 MiB`
- 基线：沿用 `v2cb1` 业务逻辑，只做 V2Ray 模块裁剪，不改鉴权、流量、在线人数、多节点、封禁、审计等业务逻辑。

## 本版修改范围

`v2lite1` 从 `v2cb1` 独立复制出来，方便以后推送到新的 GitHub 仓库。

本版只做以下裁剪：

- `main/distro/all/all.go`：只注册当前 SSPanel VMess 单端口后端必须的模块。
- `main/jsonlite/jsonlite.go`：新增 SSPanel 专用轻量 JSON loader，绕开通用 `infra/conf` 配置解析链。

保留模块：

- SSPanel runtime：`app/sspanel`
- VMess inbound：`proxy/vmess/inbound`
- 出站：`freedom`
- 拒绝/封禁需要的 `blackhole`
- 基础组件：`dispatcher`、`proxyman inbound/outbound`、`policy`、`log`、`stats`、`dns`、`router`
- TCP transport：`transport/internet/tcp`

裁剪模块：

- HTTP proxy
- SOCKS proxy
- Trojan
- VLESS
- Shadowsocks
- VMess outbound
- Dokodemo-door
- DNS proxy
- MTProto
- QUIC
- KCP
- WebSocket
- mKCP/HTTP/DomainSocket 等不在当前 Docker 配置里使用的 transport
- `infra/conf` 通用配置解析链

## 配置兼容范围

`v2lite1` 只保证兼容当前 Docker entrypoint 生成的 SSPanel 专用配置：

- `log`
- `sspanel`
- `policy`
- `outbounds`，且只支持 `freedom`

`sspanel` 字段已对齐原 `infra/conf/sspanel.go` 的 Docker 字段名：

- `nodeid`
- `nodeids`
- `checkRate`
- `SpeedTestCheckRate`
- `paneltype`
- `usemysql`
- `downWithPanel`
- `trafficReportSec`
- `aliveIpReportSec`
- `nodeReportSec`
- `onlineReportSec`
- `mysql.host`
- `mysql.port`
- `mysql.user`
- `mysql.password`
- `mysql.dbname`

重要限制：

- 轻量版不再作为通用 V2Ray JSON 运行器使用。
- 如果未来要手写复杂 V2Ray JSON，例如 HTTP/SOCKS/Trojan/VLESS/Shadowsocks/WS/KCP/QUIC，这个镜像不会支持。
- 当前目标是 SSPanel VMess 单端口后端，因此这个限制符合本版定位。

## 验证记录

远端测试服务器：`remote Debian build host`

编译环境：

- V2Ray：`4.32.1`
- Go：`go1.15.15 linux/amd64`
- 目标系统：Debian 11 slim Docker runtime

测试命令：

```bash
go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound
```

结果：

```text
?    v2ray.com/core/main/jsonlite             [no test files]
?    v2ray.com/core/main/distro/all           [no test files]
?    v2ray.com/core/app/sspanel               [no test files]
?    v2ray.com/core/common/sspanelruntime     [no test files]
?    v2ray.com/core/proxy/vmess/inbound       [no test files]
```

依赖裁剪检查：

```bash
go list -deps ./main | grep -E 'infra/conf|proxy/(http|socks|trojan|vless|shadowsocks)|transport/internet/(kcp|quic|websocket)' || true
```

结果为空，表示这些模块没有被最终 `main` 依赖拉入。

Docker smoke test：

```bash
docker run --name v2lite1-smoke --rm \
  -e node_id=37 \
  -e MYSQLHOST=127.0.0.1 \
  -e MYSQLDBNAME=sspanel \
  -e MYSQLUSR=root \
  -e MYSQLPASSWD=bad \
  -e PRINT_CONFIG=1 \
  sadno/v2lite1:latest
```

结果：

- 配置正确生成，`nodeid=37`、`nodeids=[37]`、周期字段和 MySQL 字段都能被读取。
- V2Ray 正常启动到 SSPanel 数据库连接阶段。
- 因为测试使用假数据库，预期失败为：

```text
Failed to start dial tcp 127.0.0.1:3306: connect: connection refused
```

## 使用命令模板

单节点：

```bash
docker run -d --name=v2lite1 \
  -e speedtest=0 \
  -e api_port=2333 \
  -e PANELTYPE=0 \
  -e usemysql=1 \
  -e downWithPanel=0 \
  -e MYSQLHOST="数据库ip" \
  -e MYSQLDBNAME="sspanel" \
  -e MYSQLUSR="数据库user" \
  -e MYSQLPASSWD="数据库密码" \
  -e MYSQLPORT=3306 \
  --network=host \
  --restart=always \
  --memory="1000m" \
  --memory-swap="2g" \
  --log-opt max-size=10m \
  --log-opt max-file=3 \
  -e node_id=37 \
  sadno/v2lite1:latest
```

多节点：

```bash
docker run -d --name=v2lite1 \
  -e speedtest=0 \
  -e api_port=2333 \
  -e PANELTYPE=0 \
  -e usemysql=1 \
  -e downWithPanel=0 \
  -e MYSQLHOST="数据库ip" \
  -e MYSQLDBNAME="sspanel" \
  -e MYSQLUSR="数据库user" \
  -e MYSQLPASSWD="数据库密码" \
  -e MYSQLPORT=3306 \
  --network=host \
  --restart=always \
  --memory="1000m" \
  --memory-swap="2g" \
  --log-opt max-size=10m \
  --log-opt max-file=3 \
  -e node_id=37,38 \
  sadno/v2lite1:latest
```

## 预期效果

相比 `v2cb1`，本版能减少：

- 二进制体积
- 被 Go runtime 可达的初始化代码和静态模块注册
- 镜像内二进制占用

注意：

- 这不是业务逻辑内存优化版，业务缓存、连接表、流量游标、封禁表等逻辑保持 `v2cb1` 一致。
- 实际长期 RSS 是否下降，需要继续用 24 小时到 1 个月测试确认。
