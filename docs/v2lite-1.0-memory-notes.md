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

## sadno/v2lite:4.0 观察记录

镜像：`sadno/v2lite:4.0`

测试重点：

- 观察 inbound 增量用户更新后，内存是否还会像 `sadno/v2lite:3.0` 一样持续爬升。
- 重点看 `inbound_rebuilds` 是否保持低位，`inbound_user_updates` 是否在用户变化时增长。
- 重点看 `heap_alloc`、`vm_rss_kb`、Docker `MEM USAGE` 的 1 小时、4 小时、8 小时、24 小时曲线。

时间记录：

| 时间 | Docker 内存 | 备注 |
| --- | ---: | --- |
| 00:29 | 115M | `sadno/v2lite:4.0` 起始观察值 |
| 03:19 | 254M | 日志时间约 19:17-19:21；`heap_alloc` 约 116-117M，`vm_rss_kb` 约 175M，`vm_hwm_kb=222512`，`active_connections` 约 216-259，`inbound_rebuilds=2`，`inbound_user_updates=0` |
| 13:14 | 289M | 日志时间约 05:05-05:13；`heap_alloc` 约 121-122M，`vm_rss_kb` 约 199-211M，`vm_hwm_kb=246112`，`active_connections` 约 423-481，`stats_user_counters=794`，`inbound_rebuilds=2`，`inbound_user_updates=0` |
| 第二天 00:06 | 311M | 日志时间约 16:02-16:06；`heap_alloc` 约 116-127M，`vm_rss_kb` 约 197-210M，`vm_hwm_kb=264044`，`active_connections` 约 343-965，`stats_user_counters` 约 1176-1178，`inbound_rebuilds=2`，`inbound_user_updates=6`，`inbound_users_added=4`，`inbound_users_removed=2` |
| 第二天 2026-07-01 10:29 | 291M | 日志时间约 02:25-02:29；`heap_alloc` 约 118-122M，`vm_rss_kb` 约 196-201M，`vm_hwm_kb=264044`，`active_connections` 约 428-652，`stats_user_counters=1256`，`inbound_rebuilds=2`，`inbound_user_updates=6` |
| 第二天 2026-07-01 12:12 | 277M | 日志时间约 04:10-04:12；`heap_alloc` 约 116-117M，`vm_rss_kb` 约 191-193M，`vm_hwm_kb=264044`，`active_connections` 约 291-331，`stats_user_counters=1280`，`inbound_rebuilds=2`，`inbound_user_updates=8`，`inbound_users_added=6`，`inbound_users_removed=2` |
| 第二天 2026-07-01 14:57 | 290M | 继续观察中；暂缺同时间段 `memory diagnostics`，目前仍处于 277-311M 波动区间 |
| 第二天 2026-07-01 22:15 | 254M | 日志时间约 14:13-14:16；`heap_alloc` 约 82-127M，`vm_rss_kb` 约 168-225M，`vm_hwm_kb=264044`，`active_connections` 约 406-531，`stats_user_counters` 约 1406-1408，`inbound_rebuilds=2`，`inbound_user_updates=18`，`inbound_users_added=12`，`inbound_users_removed=6` |
| 第三天 2026-07-02 13:16 台北时间 | 257M | 日志时间约 05:13-05:16；`heap_alloc` 约 120-121M，`vm_rss_kb` 约 198-201M，`vm_hwm_kb=264044`，`active_connections` 约 347-396，`stats_user_counters=1530`，`inbound_rebuilds=2`，`inbound_user_updates=26`，`inbound_users_added=14`，`inbound_users_removed=12` |
| 第三天 2026-07-02 21:20 | 263M | 日志时间约 13:16-13:20；`heap_alloc` 约 120-121M，`vm_rss_kb` 约 199-200M，`vm_hwm_kb=264044`，`active_connections` 约 429-463，`stats_user_counters=1606`，`retiring_users=1`，`inbound_rebuilds=2`，`inbound_user_updates=32`，`inbound_users_added=16`，`inbound_users_removed=16` |
| 第三天 2026-07-02 23:25 | 239M | 日志时间约 15:22-15:25；`heap_alloc` 约 92-94M，`vm_rss_kb` 约 160-161M，`vm_hwm_kb=264044`，`active_connections` 约 284-294，`stats_user_counters=1624`，`retiring_users=0`，`inbound_rebuilds=2`，`inbound_user_updates=32` |
| 第四天 2026-07-03 14:01 | 274M | 日志时间约 05:57-06:00；`heap_alloc` 约 112-115M，`vm_rss_kb` 约 210-215M，`vm_hwm_kb=264044`，`active_connections` 约 648-756，`stats_user_counters=1684`，`retiring_users=0`，`inbound_rebuilds=2`，`inbound_user_updates=36`，`inbound_users_added=16`，`inbound_users_removed=20` |

03:19 诊断判断：

- Docker `MEM USAGE` 比进程 `vm_rss_kb` 高，当前更像 Docker/cgroup 视角高于 V2Ray 进程 RSS，而不是 Go heap 直接涨到 254M。
- `heap_alloc` 稳在约 116M，明显低于 `sadno/v2lite:3.0` 四小时样本里的约 294M 到 296M。
- `inbound_rebuilds=2` 没有继续增长，说明 4.0 的 inbound 重建控制目前有效。
- `inbound_user_updates=0` 表示这段时间用户列表没有触发增量变更，后续如果用户变化时应观察这个值是否增长而 `inbound_rebuilds` 仍保持低位。

13:14 诊断判断：

- `heap_alloc` 约 121-122M，比 03:19 只增加约 5M，未出现 `sadno/v2lite:3.0` 那种 heap 拉到约 300M 的情况。
- `vm_rss_kb` 约 199-211M，进程最高水位 `vm_hwm_kb=246112`，仍低于 Docker `MEM USAGE=289M`。
- `active_connections` 约 423-481，比 03:19 高不少，RSS 上升符合连接数上升后的真实占用。
- `inbound_rebuilds=2` 仍未增长，4.0 针对 inbound 重建的优化目前看是有效的。
- `stats_user_counters=794` 比 03:19 的约 398 增加明显，需要继续观察它是否随在线/活跃用户回落；如果长期只涨不降，下一步应重点处理 stats counter 生命周期。

第二天 00:06 诊断判断：

- `heap_alloc` 约 116-127M，仍未出现持续性 heap 膨胀；比 13:14 只有小幅波动。
- `vm_rss_kb` 约 197-210M，进程最高水位 `vm_hwm_kb=264044`，仍低于 Docker `MEM USAGE=311M`。
- `inbound_user_updates=6`、`inbound_users_added=4`、`inbound_users_removed=2`，说明用户列表已经发生变更，并且走了 4.0 的增量更新路径。
- `inbound_rebuilds=2` 没有因为用户增删继续增长，4.0 的核心优化已在真实运行中生效。
- `stats_user_counters` 约 1176-1178，继续增长，这是目前最值得作为下一轮优化目标的指标。
- `active_connections` 峰值样本到 965 时，`heap_alloc` 约 127M、`vm_rss_kb` 约 210M，这个连接负载下的进程内存表现比 `sadno/v2lite:3.0` 明显更稳。

第二天 2026-07-01 10:29 诊断判断：

- Docker `MEM USAGE` 从第二天 00:06 的 311M 回落到 291M，说明目前不是单向持续膨胀。
- `heap_alloc` 约 118-122M，仍然稳定在 120M 左右。
- `vm_rss_kb` 约 196-201M，进程 RSS 也没有跟着 Docker 统计继续上涨。
- `inbound_rebuilds=2`、`inbound_user_updates=6` 保持不变，说明没有新增 full rebuild，增量更新后的状态稳定。
- `stats_user_counters=1256`，比第二天 00:06 的约 1178 又增加约 78；这个指标仍是下一版最值得继续处理的点。

第二天 2026-07-01 12:12 诊断判断：

- Docker `MEM USAGE` 继续从 291M 回落到 277M，进一步证明 4.0 当前不是单向持续膨胀。
- `heap_alloc` 约 116-117M，回到 03:19 附近水平。
- `vm_rss_kb` 约 191-193M，随 `active_connections` 降到约 291-331 而下降。
- `inbound_user_updates` 从 6 增加到 8，`inbound_users_added` 从 4 增加到 6，说明又发生了用户增量加入。
- `inbound_rebuilds=2` 仍然不变，证明用户增量变化继续没有触发 full inbound rebuild。
- `stats_user_counters=1280` 继续缓慢增长，仍是后续优化优先级最高的疑点。

第二天 2026-07-01 22:15 诊断判断：

- Docker `MEM USAGE` 回到 254M，低于第二天 00:06、10:29、12:12、14:57 的记录。
- `heap_alloc` 在样本中最低降到约 82.8M，说明 Go heap 可以被正常回收，不是持续泄漏。
- `vm_rss_kb` 最低降到约 168M，进程 RSS 也能回落。
- `inbound_user_updates` 已经增加到 18，`inbound_users_added=12`、`inbound_users_removed=6`，用户列表变动明显。
- `inbound_rebuilds=2` 仍然不变，进一步确认 4.0 的增量更新路径稳定工作。
- `stats_user_counters` 继续涨到约 1408，这是目前唯一还在持续增长的核心指标，下一版应优先处理 stats counter 清理和复用策略。

第三天 2026-07-02 13:16 台北时间诊断判断：

- Docker `MEM USAGE=257M`，与第二天 22:15 的 254M 基本持平，第三天仍没有回到 300M 以上。
- `heap_alloc` 约 120-121M，仍在稳定区间。
- `vm_rss_kb` 约 198-201M，进程 RSS 没有继续抬高，最高水位 `vm_hwm_kb=264044` 也没有刷新。
- `inbound_user_updates` 从 18 增加到 26，`inbound_users_removed` 从 6 增加到 12，说明用户增删仍在持续发生。
- `inbound_rebuilds=2` 仍然不变，进一步确认用户增删没有触发 full inbound rebuild。
- `stats_user_counters=1530`，继续增长但当前尚未反映为 heap/RSS 持续上涨；一个月长测中继续记录它的每日增速。

第三天 2026-07-02 21:20 诊断判断：

- Docker `MEM USAGE=263M`，仍处于第三天 250-260M 左右的稳定区间。
- `heap_alloc` 约 120-121M，`vm_rss_kb` 约 199-200M，最高水位 `vm_hwm_kb=264044` 未刷新。
- `active_connections` 约 429-463，连接数比 13:16 略高，但内存没有明显抬升。
- `inbound_user_updates` 从 26 增加到 32，`inbound_users_added=16`、`inbound_users_removed=16`，用户增删继续发生。
- `inbound_rebuilds=2` 仍不变，4.0 对用户列表变更的增量更新路径持续稳定。
- `retiring_users=1` 正常，表示有少量刚移除用户处于流量 cursor grace 期。
- `stats_user_counters=1606`，继续缓慢增长，仍列为后续优化观察点。

第三天 2026-07-02 23:25 诊断判断：

- Docker `MEM USAGE=239M`，第三天夜间继续回落，是当前后段观察中的低位。
- `heap_alloc` 约 92-94M，明显低于 21:20 的约 120M，Go heap 能随负载下降。
- `vm_rss_kb` 约 160-161M，进程 RSS 也随连接数下降而明显回落。
- `active_connections` 约 284-294，连接负载降低后内存同步降低，说明当前内存主要受实时负载影响。
- `inbound_rebuilds=2`、`inbound_user_updates=32` 保持，用户增量更新路径仍稳定。
- `retiring_users=0`，说明前一段 grace 期用户已完成清理。
- `stats_user_counters=1624`，较 21:20 的 1606 小幅增加，但当前没有推动 heap/RSS 持续上涨。

第四天 2026-07-03 14:01 诊断判断：

- Docker `MEM USAGE=274M`，第四天仍在 239-311M 的已观察波动区间内。
- `heap_alloc` 约 112-115M，继续维持在稳定区间，没有出现持续爬升。
- `vm_rss_kb` 约 210-215M，随 `active_connections` 升到约 648-756 而上升，符合连接负载变化。
- `vm_hwm_kb=264044`，最高水位仍未刷新。
- `inbound_user_updates` 从 32 增加到 36，`inbound_users_removed` 从 16 增加到 20，用户变更继续发生。
- `inbound_rebuilds=2` 仍不变，第四天依然没有因为用户变更触发 full inbound rebuild。
- `stats_user_counters=1684`，继续缓慢增长；当前仍未表现为 heap/RSS 持续上涨。
- 本次最后一条日志尾部被截断，`inbound_users` 以后两条完整日志的 `2272` 为准。

## sadno/v2lite:5.0 观察记录

镜像：`sadno/v2lite:5.0`

测试重点：

- 4.0 继续作为稳定基线观察。
- 5.0 专门观察 `stats_user_counters` 是否能被压住。
- 同时确认 `heap_alloc`、`vm_rss_kb`、流量上报、在线上报、用户增量更新不回退。

新增观察字段：

- `idle_traffic_counter_users`
- `stats_counters_unregistered`

预期：

- `stats_user_counters` 不再长期单向上涨，或上涨速度明显低于 4.0。
- `idle_traffic_counter_users` 可以短暂出现，达到 grace 后应下降。
- `inbound_rebuilds` 应继续保持低位。

时间记录：

| 时间 | Docker 内存 | 备注 |
| --- | ---: | --- |
| 2026-07-03 | 待测试 | 已推送 `sadno/v2lite:5.0`，等待生产测试机观察 |
| 运行 40 小时，2026-07-05 | 124M | `heap_alloc` 约 52-53M，`vm_rss_kb` 约 105-106M，`vm_hwm_kb=143452`，`stats_user_counters` 约 178-182，`idle_traffic_counter_users` 约 25-30，`active_connections` 约 412-454，`cached_users=1139`，`inbound_users=1139`，`inbound_rebuilds=1`，`inbound_user_updates=4` |

运行 40 小时诊断判断：

- Docker `MEM USAGE=124M`，明显低于 4.0 长测中常见的 239-311M 区间。
- `heap_alloc` 约 52-53M，`vm_rss_kb` 约 105-106M，进程内存表现非常低。
- `vm_hwm_kb=143452`，最高 RSS 水位约 140M，远低于 4.0 的 `vm_hwm_kb=264044`。
- `stats_user_counters` 约 178-182，对比 4.0 第四天的约 1684，5.0 的 idle counter 清理已经明显生效。
- `idle_traffic_counter_users` 约 25-30，说明有少量用户正在等待达到 idle grace 后清理，属于预期现象。
- `active_connections` 约 412-454，同时内存仍保持低位，说明 5.0 在实际连接负载下没有明显副作用。
- `inbound_rebuilds=1`，`inbound_user_updates=4`，说明用户增量更新正常，且 full rebuild 没有异常发生。
- 这台测试机 `cached_users=1139`、`inbound_users=1139`，规模约为 4.0 那台观察节点的一半，因此最终还需要继续在更大节点上对比，但 5.0 方向已经非常明确。

稳定性反馈：

- 5.0 出现断流现象。
- 断流来源暂时不好判断，5.0 暂不替代 `sadno/v2lite:4.0`。
- 4.0 和 5.0 都继续长期观察。
- 下一步重点确认断流是否与 `stats_counters_unregistered`、`idle_traffic_counter_users`、idle counter 实际 unregister 动作，或 active connection 计数不准相关。

## sadno/v2lite:5.1 观察记录

镜像：`sadno/v2lite:5.1`

定位：5.1 是诊断版，不是正式替代版。

和 5.0 的差异：

- 保留 5.0 的 idle counter 判断逻辑。
- 记录达到 idle grace、理论上可以 unregister 的用户数。
- 不实际执行 idle user traffic counter 的 `UnregisterCounter`。
- 不重置 idle user 的 traffic cursor。
- removed user 的 retiring grace 清理保持不变，因为这是 4.0 已经验证过的稳定逻辑。

新增/重点观察字段：

- `idle_traffic_counter_users`
- `idle_counter_unregister_candidates`
- `stats_counters_unregistered`

判断方式：

- 如果 5.1 不断流而 5.0 断流，问题更可能与 idle counter 的实际 unregister 动作或时机有关。
- 如果 5.1 也断流，问题可能和 5.0 的 counter 清理无关，需要继续查网络、连接生命周期、V2Ray 或节点环境。
- 如果 5.1 的 `stats_user_counters` 继续像 4.0 那样增长，说明 5.0 的内存收益确实来自实际 counter unregister。

时间记录：

| 时间 | Docker 内存 | 备注 |
| --- | ---: | --- |
| 2026-07-05 | 待测试 | 准备推送 `sadno/v2lite:5.1`，等待测试机观察 |
