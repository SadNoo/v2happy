# sadno/v2lite:1.0 内存测试版记录

日期：2026-06-28

镜像目标：`sadno/v2lite:1.0`

本版基础：当前 `v2lite1` 代码线，继续保持 V2Ray 4.32.1 / Go 1.15.15 / Debian 11 runtime。

本版原则：

- 只推 Docker 镜像。
- 暂不推 GitHub。
- 以 `sadno/v2lite` 作为后续轻量测试镜像命名空间。
- 保留 SSPanel VMess 单端口业务逻辑，重点压长期运行内存。

## 本版修改点

### 1. `blockip` 不再启动全量加载历史记录

旧行为：

- `lastBlockIPSync = 0` 时查询 `blockip WHERE datetime > 0`。
- 如果 `blockip` 表历史记录很多，启动时会把大量旧 IP 拉进内存。
- 本地 `blockedIPs` map 没有 TTL，可能长期保留旧记录。

新行为：

- 首次启动只读取最近 `3600` 秒的 `blockip`。
- 后续按 `datetime` 增量同步。
- 本地 `blockedIPs` 增加 TTL 清理。
- 本地最多保留 `20000` 个封禁 IP。
- 单次查询最多读取 `50000` 条，命中 limit 会打印日志。

风险：

- 如果面板把非常久以前的 `blockip` 当成永久封禁，本版不会再启动加载这些旧记录。
- 这更接近“后端只同步最近封禁事件”的模式，也能避免历史表撑爆内存。

### 2. 增加活动连接计数

新增：

- VMess 请求通过来源 IP、目标地址/端口/规则检查后，记录 active connection。
- 请求结束时自动减一。
- 内存诊断日志新增：
  - `active_users`
  - `active_connections`

用途：

- 判断内存高是因为真实长连接多，还是对象/counter 没释放。
- 保护 stats counter 清理逻辑，避免仍有连接时删 counter 导致漏流量。

### 3. retiring 用户结束后清理 V2Ray stats counter

旧行为：

- V2Ray dispatcher 会按用户创建：
  - `user>>>EMAIL>>>traffic>>>uplink`
  - `user>>>EMAIL>>>traffic>>>downlink`
- 用户离开可用列表后，业务会清理 `lastTraffic`，但 V2Ray stats manager 里的 counter 不会 unregister。

新行为：

- 用户从可用列表移除后，仍进入 retiring grace。
- grace 内继续采集尾流量。
- grace 到期后，如果 `active_connections=0`：
  - 读取过最终 counter 值后，删除 uplink/downlink counter。
  - 删除 retiring user 和 traffic cursor。
- 同步日志新增：
  - `stats_counters_unregistered`

风险：

- 当前实现只在 active connection 为 0 时清理，避免正在传输的连接丢流量。
- 如果活动连接计数异常不归零，counter 会保守保留，不会强删。

### 4. `alive_ip` 缓存增加上限

旧行为：

- 上传成功会清空 `aliveIPs`。
- 上传失败会 restore。
- 如果数据库异常或 IP 高频变化，map 可能持续增长。

新行为：

- 每用户最多记录 `8` 个 IP。
- 每节点最多缓存 `20000` 条 alive IP 记录。
- 超过上限会跳过新增记录。

风险：

- 不影响鉴权和设备限制。
- 面板侧 `alive_ip` 诊断细节可能少一些，但在线用户数仍按用户维度统计。

### 5. 默认连接策略进一步压低

旧轻量配置：

```json
{
  "connIdle": 180,
  "bufferSize": 128
}
```

新测试配置：

```json
{
  "connIdle": 120,
  "bufferSize": 64
}
```

预期：

- 更快释放空闲连接。
- 降低每连接 pipe buffer 上限。
- 对长期 RSS 和高并发连接内存更友好。

风险：

- 极限吞吐可能低于 `bufferSize=128`。
- 高延迟、慢速客户端更容易触发 backpressure。
- 需要测试速度和连接稳定性。

## 重点观察日志

每 300 秒会打印：

```text
SSPanel INFO: memory diagnostics ...
```

重点看：

- `heap_alloc`
- `heap_inuse`
- `heap_released`
- `sys`
- `goroutines`
- `stats_counters_total`
- `stats_user_counters`
- `blocked_ips`
- `active_users`
- `active_connections`
- `alive_ip_pending_users`
- `alive_ip_pending_records`
- `retiring_users`
- `last_traffic_cursors`
- `inbound_rebuilds`

判断方式：

- `active_connections` 高：内存可能是真实连接占用。
- `stats_user_counters` 长期增长不下降：counter 清理还需要继续加强。
- `blocked_ips` 很高：面板封禁事件量仍然很大，需要再降低 TTL 或加数据库清理。
- `heap_alloc` 低但 Docker RSS 高：更像 Go 1.15 RSS 回收/内存碎片。
- `goroutines` 长期增长：重点排查连接未释放。

## 建议测试方法

使用与生产相同的节点和数据库跑 24 小时：

```bash
docker run -d --name=v2lite \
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
  sadno/v2lite:1.0
```

多节点：

```bash
docker run -d --name=v2lite \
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
  sadno/v2lite:1.0
```

## 回滚建议

如果速度明显下降或连接稳定性变差：

- 先回滚到 `sadno/v2lite1:latest` 或 `sadno/v2cb1:latest`。
- 下一版可以保留 blockip/counter/alive_ip 改动，但把 `bufferSize` 回调到 `128`，`connIdle` 回调到 `180`。
