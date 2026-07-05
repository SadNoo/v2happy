# v2cb1 Block/Audit Feature Notes

日期：2026-06-28

镜像：`sadno/v2cb1:latest`

Docker digest：`sha256:ae80247bff80b566e175926872e9429bf500959c9d5e6429e28a9ff4ab1beea8`

基础：`sadno/v2m2:latest`

## 本版目标

`v2cb1` 是新的 SSPanel 封禁/审计功能测试线，不覆盖 `v2m2` 内存测试线。

本版继承 v2m2 的内存参数：

- `connIdle = 180`
- `bufferSize = 128`
- `GOGC = 50`
- 每 300 秒内存诊断时低频执行 `debug.FreeOSMemory()`

## 已实现

- `blockip`
  - 启动时加载当前节点历史封禁 IP。
  - 后续按 `datetime` 增量同步。
  - 命中来源 IP 时拒绝连接，日志原因：`blockedip`。

- `unblockip`
  - 按 `datetime` 增量同步。
  - 命中后从本地 blocked IP cache 移除。

- `user.disconnect_ip`
  - 保留原有设备限制拒绝逻辑。
  - 日志原因：`disconnect_ip`。

- `user.forbidden_ip`
  - 加入用户缓存。
  - 当 VMess 请求目标地址和列表精确匹配时拒绝。
  - 日志原因：`forbidden_ip`。

- `user.forbidden_port`
  - 加入用户缓存。
  - 支持单端口和 `from-to` 端口段。
  - 日志原因：`forbidden_port`。

- `detect_list`
  - 读取 `detect_list.regex`。
  - 规则变更时重新编译正则。
  - 坏正则跳过并记录 warning，不导致后端退出。
  - 对 VMess 请求目标地址和 `address:port` 做匹配。
  - 命中后拒绝，日志原因：`blockedrule`。

- `detect_log`
  - 命中 detect rule 后按用户和规则去重缓存。
  - 同步周期内批量写入 `detect_log(user_id, list_id, datetime, node_id)`。
  - 待上传缓存有上限，避免数据库异常时无限增长。

## 明确限制

本版不做 HTTPS 解密，也不做 MITM。

因此 `detect_list.regex` 当前只能匹配 VMess 请求头能看到的目标地址或域名，以及 `address:port`。对于 HTTPS URL path、页面内容、邮件正文等不可见内容，本版不会假装可以识别。

## 已验证

远端构建机验证：

- `go test ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound`
- Docker smoke test 可生成配置并启动到数据库连接阶段。
- 假数据库连接失败属于预期结果。

## 需要测试反馈

- 正常连接是否受影响。
- 内存是否接近 v2m2。
- `blockip` 是否能拒绝来源 IP。
- `unblockip` 是否能解除本地封禁。
- `forbidden_ip` 是否能按目标地址拒绝。
- `forbidden_port` 是否能按目标端口拒绝。
- `detect_list.regex` 命中后是否拒绝并写入 `detect_log`。
