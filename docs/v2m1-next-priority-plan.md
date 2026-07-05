# v2m1 后续优先需求与内存优化讨论

日期：2026-06-28

当前基线：

- 正式可回滚镜像：`sadno/v2c3:latest`
- 当前内存测试镜像：`sadno/v2m1:latest`
- 当前测试反馈：昨日约 8 小时运行从 80M 膨胀到 600M；今日 `v2m1` 约 8 小时后约 400M。说明 `v2m1` 的内存策略有效，但还没有达到目标。

## 第一优先级：补齐 SSPanel 封禁与审计能力

新增首要需求：后端需要从 SSPanel 读取并执行封禁 IP、审计规则、用户禁用目标，并能向面板回报触发记录。

这个需求排在下一轮功能开发第一位，高于新的性能实验。原因是它属于面板功能对齐，不只是优化项。

### 已确认的面板数据源

来自原 SSPanel 项目现有代码和 SQL，不允许自造不存在的 API。

- `user.forbidden_ip`
  - 用户级禁止访问 IP 或目标。
  - 已在 Mod_Mu 用户列表字段中返回。

- `user.forbidden_port`
  - 用户级禁止访问端口。
  - 已在 Mod_Mu 用户列表字段中返回。

- `user.disconnect_ip`
  - 用户设备数限制后的断开 IP。
  - 当前后端已经读取并用于拒绝连接。

- `detect_list`
  - 审计规则表。
  - 字段包括 `id`、`name`、`text`、`regex`、`type`。

- `detect_log`
  - 审计命中日志表。
  - 字段包括 `user_id`、`list_id`、`datetime`、`node_id`。

- `blockip`
  - 节点封禁 IP 表。
  - 字段包括 `nodeid`、`ip`、`datetime`。

- `unblockip`
  - 解封 IP 表。
  - 字段包括 `userid`、`ip`、`datetime`。

### 已确认的面板接口语义

原 SSPanel 的 Mod_Mu 控制器里已有这些行为：

- `get_detect_logs`
  - 返回 `DetectRule::all()`，即所有 `detect_list` 规则。

- `addDetectLog`
  - 接收 `data`，每条包含 `list_id`、`user_id`。
  - 后端需要补上当前 `node_id`，写入 `detect_log`。

- `get_blockip`
  - 返回最近 60 秒内的 `blockip` 记录。

- `get_unblockip`
  - 返回最近 60 秒内的 `unblockip` 记录。

当前 Go 后端主要是数据库直连模式，因此实现时优先直接使用这些表；如果保留 API 模式，也必须按以上接口语义对齐。

### 参考后端已有能力

最早参考的后端日志中确认存在：

- `Successfully upload 0 DetectedLog`
- `Successfully update ... DetectRule`
- `Currently having 17 DetecRules`
- `Start Update BlockIPs last 0 current 35311`
- `Successfully update 35311 BlockIPs`
- `Currently having 35311 BlockIPs`

参考后端的 V2Ray 配置中也有这些黑洞出口：

- `blocked`
- `blockedrule`
- `blockedip`
- `blockedNodeUserLimited`
- `block`

我们后续不需要照搬日志文案，但功能上要覆盖这些方向：

- 协议或目标命中审计规则后阻断。
- 命中节点封禁 IP 后阻断。
- 命中用户设备限制 IP 后阻断。
- 命中用户级 forbidden IP/port 后阻断。
- 命中审计规则时批量回报 `detect_log`。

### 需要实现的功能清单

1. 读取并缓存 `detect_list`
   - 按固定周期同步。
   - 支持规则新增、删除、修改。
   - 编译正则时要容错，坏规则不能导致后端退出。

2. 读取并应用 `blockip` / `unblockip`
   - 支持按 `node_id` 过滤节点封禁。
   - 支持增量更新。
   - 需要确认 `unblockip` 的实际语义：是用户申请解封记录，还是后端应该立即从本地 block map 移除。

3. 支持 `user.forbidden_ip`
   - 加入用户缓存结构。
   - 连接时或路由时拒绝访问这些目标。

4. 支持 `user.forbidden_port`
   - 加入用户缓存结构。
   - 连接时或路由时拒绝访问这些端口。

5. 记录并批量上传 `detect_log`
   - 命中规则时只保存必要字段：`user_id`、`list_id`、`node_id`。
   - 按周期批量写库，避免每次命中都写数据库。
   - 对重复命中做短时间去重，避免写爆 `detect_log`。

6. 路由/拒绝动作要可观测
   - 日志需要清楚区分：
     - `INFO`
     - `WARNING`
     - `ERROR`
   - 日志里标明命中类型：`blockedrule`、`blockedip`、`forbidden_ip`、`forbidden_port`、`disconnect_ip`。

### 重要限制

不做 HTTPS 解密，不做 MITM。因此后端不能可靠看到 HTTPS URL 的完整路径和页面内容。

可可靠处理的内容主要是：

- 目标 IP
- 目标端口
- 可见域名、SNI、Host 或 V2Ray sniffing 能识别到的域名
- V2Ray 可识别协议，例如 BitTorrent

如果 `detect_list.regex` 里有针对完整 URL path、邮件内容或 HTTP 明文内容的规则，需要逐条判断 V2Ray 4.32.1 能否提供足够上下文，不能假装全部都能识别。

## 第二优先级：继续降低运行内存

### 当前结论

`v2m1` 已经比 `v2c3` 有明显改善：

- `v2c3`：约 8 小时从 80M 增长到 600M。
- `v2m1`：约 8 小时后约 400M。

这说明降低 `bufferSize`、缩短连接 idle、启用更积极的 GC/RSS 归还方向是有效的。但 400M 仍然高于目标，目标应继续向 150M 左右靠近。

### 下一步必须先看诊断日志

`v2m1` 已加入周期性内存诊断日志。下一步判断方向前，需要至少提供启动后、运行中、内存升高后三组日志：

```text
SSPanel INFO: memory diagnostics ...
```

重点看这些字段：

- `alloc`
- `heap_alloc`
- `heap_inuse`
- `heap_idle`
- `heap_released`
- `sys`
- `num_gc`
- `goroutines`
- `stats_counters_total`
- `stats_user_counters`
- `alive_ip_pending_users`
- `alive_ip_pending_records`
- `retiring_users`
- `last_traffic_cursors`
- `disconnected_users`
- `cached_users`
- `inbound_users`
- `inbound_rebuilds`

### 如何根据日志判断问题

- 如果 `heap_alloc` 不高，但 Docker RSS 很高：
  - 更像 Go runtime / V2Ray buffer / OS RSS 回收问题。
  - 下一步可测试更激进的 `GOGC`、周期性 `debug.FreeOSMemory()`、继续降低 buffer。

- 如果 `heap_inuse` 和 `heap_alloc` 都持续升高：
  - 更像对象仍被引用，可能是 map、stats counter、连接状态或用户缓存没有释放。

- 如果 `goroutines` 持续升高：
  - 需要重点查连接是否没有按预期释放。
  - 可能要加活动连接数统计。

- 如果 `stats_user_counters` 持续升高：
  - 需要做 V2Ray stats counter 清理或替代方案。

- 如果 `inbound_rebuilds` 很高：
  - 用户列表、规则或断开 IP 的更新导致 inbound 频繁重建，需要减少重建。

- 如果 `alive_ip_pending_records` 或 `disconnected_users` 持续升高：
  - 需要给这些 map 加硬上限和失败回退策略。

### 下一轮可测试的内存方案

建议下一轮只做内存测试，不和封禁/审计功能混在同一个镜像里。

候选测试镜像可以命名为 `sadno/v2m2`。

优先尝试：

1. `bufferSize` 从 `256` 降到 `128`
   - 预期降低每连接缓冲内存。
   - 风险是极限吞吐可能下降，但普通用户体感通常不明显。

2. `connIdle` 从 `240` 降到 `180`
   - 更快释放空闲连接。
   - 风险是长时间空闲连接更早断开。

3. `GOGC` 从 `80` 降到 `50`
   - 更积极 GC。
   - 风险是 CPU 略微增加。

4. 在大批量用户同步、inbound 重建或 traffic 上报后谨慎触发 `debug.FreeOSMemory()`
   - 只在低频路径触发，不能每分钟乱触发。
   - 风险是触发时 CPU 有小尖峰。

5. 增加活动连接统计
   - 用来确认 400M 是真实连接占用，还是对象未释放。

### 更大的结构性优化方向

这些不建议一次性全做，适合根据诊断日志逐个验证：

1. 精简 `inboundUsers` 备份
   - 当前为安全回滚保存完整用户列表，会占一份额外内存。
   - 可改为只保存最小恢复信息。

2. 清理 retired users 的 V2Ray stats counter
   - 当前已经有 retiring grace，避免流量漏报。
   - 下一步可以在 grace 结束后尝试注销或隔离 counter。

3. 避免 `disconnect_ip` / forbidden 字段变化触发完整 inbound 重建
   - 这些更适合作为独立运行时规则 map。
   - 用户 UUID、level、alterId、email 没变时，不应该动 inbound。

4. 限制 `alive_ip`、`disconnect_ip`、traffic cursor 的 map 最大容量
   - 数据库异常时不能无限堆积。

5. 研究替代 V2Ray user stats counter
   - 如果 V2Ray 内置 stats 是主要内存来源，可考虑在代理链路里做轻量计数。
   - 这是大改，必须先证明 stats counter 是主要来源。

6. 分离多节点运行时
   - 多节点时每个节点独立 inbound、用户缓存、规则缓存。
   - 要避免重复缓存完全相同的用户和规则。

## 推荐执行顺序

1. 先确认本文件中的第一优先级需求。
2. 收集 `v2m1` 的三组 `memory diagnostics` 日志。
3. 如果先做功能：新建规则功能测试镜像，避免和内存实验混合。
4. 如果先做内存：基于 `v2m1` 新建 `sadno/v2m2`，只改内存参数和诊断，不加入审计封禁功能。
5. 测试稳定后，再把功能分支和内存优化分支合并。

当前建议：下一步先不要把“审计封禁功能”和“内存极限压缩”放进同一版测试镜像。这样任何内存变化、速度变化或封禁误判都更容易定位。
