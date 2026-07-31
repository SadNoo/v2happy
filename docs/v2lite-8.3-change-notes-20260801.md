# V2Lite 8.3 变更说明

日期：2026-08-01

基线：`v2lite/8.2`，提交 `5f5c7a9abf169ea0148b8e55ad48c3cf03f6d4a8`

目标分支：`v2lite/8.3`

## 范围

8.3 继续保持精简运行方向：SSPanel 直连 MySQL、VMess 入站、TCP 监听/承载和 freedom 直连出站。`main/distro/all` 只显式登记 TCP 监听传输，不登记 KCP、QUIC、WebSocket、HTTP、SOCKS、VLESS、Trojan 或 Shadowsocks。V2Ray core 仍会传递加载内部 UDP dialer，但 8.3 在 VMess 命令入口和 Mux 逻辑会话入口都拒绝非 TCP 目标，因此客户端不能通过本入站转发 UDP。

本轮没有创建或修改 Docker/Dockerfile，也没有发布镜像。Docker 构建和部署验证需在分支确认后单独进行。

## 回滚基线

- 8.2 基线提交：`5f5c7a9abf169ea0148b8e55ad48c3cf03f6d4a8`
- 8.3 开发分支：`v2lite/8.3`
- 8.3 的首个父提交保持为上述 8.2 基线，可直接按该提交比较或回滚。

## SSPanel 同步与授权

- 用户列表先作为 pending 快照处理。快照变化时先暂停新连接准入；只有 VMess 入站更新成功后，才原子发布运行时用户/策略并提交缓存签名。失败会保持 fail-closed，不会重新放行已被新快照撤权的用户，并在下一轮重新确认；若面板回滚到已生效的旧快照，确认入站一致后会恢复旧准入。
- VMess 物理连接和 Mux 新逻辑会话的连接计数入口会再次确认用户仍位于当前准入快照。已经删除、到期或流量耗尽的用户不能依靠旧 Mux 物理连接继续创建逻辑会话。
- Mux 每个新逻辑会话会重新检查物理连接的来源 IP 和当前目标策略。
- 用户撤权与流量 Counter 生命周期分离：验证器立即撤销用户，但只要仍有 Counter、活跃连接或流量游标，该用户就保留在 retiring 队列完成最后流量收集。
- `App.Close` 改为生命周期状态机、context 取消、等待启动/同步循环退出和 `sync.Once` 幂等清理；首次同步失败也会关闭 hook、入站和数据库资源。Starting、Closing 和 Closed 状态的新准入均 fail-closed。

## VMess 与 Mux 运行时

- Mux session ID 在执行策略检查和 outbound dispatch 前原子预留。重复 ID 不再触发额外 DNS/拨号，失败路径会释放预留。
- VMess 物理连接只接受 TCP 与 Mux 命令，明确拒绝 UDP 和未知命令；Mux `NEW` 会在 outbound dispatch 前拒绝 UDP 或未知网络目标。
- Mux worker 退出时统一中断物理输入、强制结束逻辑 session 并关闭输出，减少连接和 goroutine 延迟释放。
- 单个 `Session.Close` 与 `SessionManager.Close` 都执行幂等的 `Interrupt` 和 `Close`，可唤醒只响应中断的阻塞 reader。
- VMess 物理连接会绑定接受它的 SSPanel hook；后续 Mux 逻辑会话和连接释放始终使用同一个 App，不会因全局 hook 轮换而错误放行或记账。
- VMess validator 的 `behaviorFused` 使用原子状态，修复读锁范围内写共享字段的竞态。
- VMess AEAD KDF 使用可重复创建的嵌套 HMAC 构造器，保持既有协议输出，并兼容现代 Go 对 hash 构造器唯一性的检查。加入固定向量 `53e9d7e1...3dc8892` 防止协议输出漂移。
- `main/distro/all` 新增显式导入白名单测试，后续直接加入非 TCP 监听传输或其他代理协议包时会失败。

## 配置契约变更

- 一个进程只接受一个 JSON 配置文件。重复使用 `-config`、同时传入多个文件或让 `-confdir` 解析出多个 JSON 文件时，会在启动前返回明确错误，不再静默只读取第一个文件。
- JSON 解析拒绝未知的顶层字段、未知的嵌套字段、第二个 JSON 值和其他尾随内容，避免拼写错误被静默忽略。
- 配置必须包含一个 `sspanel` 对象，并满足以下条件：
  - 至少提供 `nodeid` 或 `nodeids`；节点 ID 必须大于 0，列表不能重复。
  - 同时提供 `nodeid` 和 `nodeids` 时，`nodeid` 必须与列表第一项一致。
  - `usemysql` 必须为 `1`，因为当前后端只实现直连 MySQL 模式。
  - 必须提供 `mysql.host`、`mysql.user` 和 `mysql.dbname`。为兼容 8.2 和 MySQL 自身认证方式，`mysql.password` 可以省略或为空。
  - `mysql.port` 未提供时继续使用既有默认值 `3306`；显式提供时范围必须是 `1` 到 `65535`。
- 配置生成器不再把错误的数字或布尔环境变量悄悄替换成默认值：
  - 数字必须是 `uint32` 范围内的无符号整数。
  - 布尔值接受 `true/false`、`1/0`、`yes/no` 和 `on/off`，其他非空值报错。
  - `MYSQLPORT` 必须在 `1` 到 `65535` 之间。
  - `node_id`/`NODE_ID` 仍支持逗号分隔、去重和原有别名，但每个值必须在 `1` 到 `4294967295` 之间。
- `checkRate`/`CHECK_RATE` 省略或设为 `0` 时，继续通过既有 `GetCheckRate()` 规则使用 `60` 秒，不引入 8.3 兼容性中断。
- 未显式设置的原有默认值保持不变，例如 MySQL 端口 `3306`、检查与上报间隔，以及布尔开关默认关闭。

## 部署前兼容性提示

- 部署脚本必须提供 `node_id`（或 `NODE_ID`）、`MYSQLHOST`、`MYSQLUSR` 和 `MYSQLDBNAME`；`MYSQLPASSWD` 可按数据库认证配置提供，也可以为空。
- 如果旧环境变量中存在拼写错误或非标准布尔/数字值，8.3 会拒绝生成配置，需要先修正环境变量。
- 原先依赖多配置覆盖或多文件 `confdir` 合并的启动方式不属于 lite 契约，需要合并为一个配置文件。

## 已执行验证

```text
go test -count=1 ./app/sspanel ./common/sspanelruntime ./common/mux ./proxy/vmess ./proxy/vmess/aead ./proxy/vmess/inbound \
  ./main/jsonlite ./main/configgen ./main/distro/all ./main

go test -race -count=1 ./app/sspanel ./common/sspanelruntime ./common/mux ./proxy/vmess \
  ./proxy/vmess/aead ./proxy/vmess/inbound ./main/jsonlite ./main/configgen ./main

go vet ./app/sspanel ./common/sspanelruntime ./common/mux ./proxy/vmess ./proxy/vmess/aead \
  ./proxy/vmess/inbound ./main/jsonlite ./main/configgen ./main/distro/all ./main
```

以上定向验证均已通过。测试使用占位数据库信息，不包含生产凭据。

本轮本机验证使用 `go1.26.5 darwin/arm64`。项目模块仍声明 `go 1.15`，新增生产代码没有使用 Go 1.15 之后才提供的语言特性或标准库 API；由于 Docker 阶段按要求延后，本轮尚未使用真实 Go 1.15 工具链重新编译，不能把上述结果当作 Go 1.15 构建证明。

另外已使用占位环境变量生成一份完整 JSON，并通过 `v2lite -test -config <generated-config>` 验证生成器输出可以被严格配置加载器接受。

依赖检查确认 `./main` 不包含 KCP、QUIC、WebSocket 或其他代理协议包。`transport/internet/udp` 仍被 V2Ray core 传递导入并注册内部 dialer，但没有 UDP listener，也没有在 `main/distro/all` 中显式登记为监听传输；VMess 直接 UDP 命令和 Mux 非 TCP 目标均在 dispatch 前拒绝。

## 本轮明确未处理

- Docker 镜像或 Dockerfile 变更。
- Docker 构建、发布和部署验证。
- 真实 SSPanel/MySQL 环境的端到端验证。
- 需要数据库 schema 的流量写回幂等账本。
- MySQL TLS 策略和证书轮换。
- 强制 `SecureEncryptionOnly`；启用前需要确认现有客户端加密模式。
- 已有 Mux 物理连接是否在撤权后立即强制断开；8.3 当前保证的是不能再创建新逻辑会话。
