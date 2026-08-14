# v2litet 1.0 多节点测试镜像说明

## 镜像定位

- Docker 镜像：`sadno/v2litet:1.0`
- 源码分支：本地 `v2litet/1.0`
- 基线：`v2lite/8.4`
- 系统与平台：Debian 11 及以上，`linux/amd64`
- 用途：一个容器承载最多三个不同端口的 SSPanel VMess 节点，验证共享资源下的长期稳定性和过载保护。

该镜像是独立多节点测试分支，不替代 `sadno/v2lite:8.4`。它保留 8.4 的鉴权、用户同步、流量、在线人数、alive IP、封禁规则、VMess 和 Mux 行为，只增加多节点资源保护与诊断。

明确不支持多个节点监听同一个端口。节点端口仍由各自面板节点的 `server` 配置解析获得。

## 1.0 修改内容

### 三层连接保护

默认限制：

| 范围 | 环境变量 | 默认值 |
| --- | --- | ---: |
| 单用户、单节点 | `MAX_CONNECTIONS_PER_USER` | 800 |
| 单节点 | `MAX_CONNECTIONS_PER_NODE` | 2500 |
| 全容器 | `MAX_CONNECTIONS_TOTAL` | 6000 |

规则按单用户、单节点、全容器的顺序检查。达到限制时只拒绝新连接，已有连接不会被主动断开；连接释放后名额立即复用。

拒绝原因：

- `connection_limit`：单用户限制。
- `node_connection_limit`：单节点限制。
- `global_connection_limit`：全容器限制。

多节点使用带节点 ID 的 VMess 用户标识，因此同一个面板用户在不同节点的单用户限制分别计算。三个节点仍共同受全容器 6000 限制。

### 按节点覆盖

可用以下格式为不同节点设置不同上限：

```bash
-e MAX_CONNECTIONS_BY_NODE="37:3000,38:2000,39:1500"
```

未列出的节点使用 `MAX_CONNECTIONS_PER_NODE`。值为 `0` 表示关闭该节点的单节点限制，但全容器限制仍生效。重复节点、未知节点、负数和超范围数值会让后端拒绝启动，避免配置错误被静默忽略。

### 文件描述符

- 镜像默认 `NOFILE_MIN=131072`。
- 入口脚本只会提高过低的 soft limit，不会降低宿主机已经更高的值。
- 推荐同时使用 `--ulimit nofile=131072:524288`，确保 Docker 提供足够的 hard limit。
- FD 使用率跨越 70%、85%、95% 时分别产生一次 INFO、WARNING、ERROR；恢复后产生一次 INFO，不会每分钟重复刷同级告警。

### 数据库连接池

| 环境变量 | 默认值 |
| --- | ---: |
| `DB_MAX_OPEN_CONNS` | 8 |
| `DB_MAX_IDLE_CONNS` | 4 |
| `DB_CONN_MAX_LIFETIME_SEC` | 300 |
| `MULTI_NODE_STAGGER_MS` | 3000 |

空闲连接数高于最大连接数时会自动钳制。提高连接池不会改变SQL数量；测试时应根据 `db_wait_count` 和 `db_wait_duration_ms` 判断8/4是否确有收益。

### 新增诊断

每个节点记录：

- 当前活动用户和连接数。
- 连接记账数与历史峰值。
- 单节点限制和拒绝次数。

全局内存诊断新增：

- `global_active_connections`
- `global_peak_connections`
- `global_connection_limit_rejected`
- `node_connection_limit_rejected`
- `open_file_descriptors`
- `nofile_soft_limit`、`nofile_hard_limit`、`fd_usage_percent`
- `db_open_connections`、`db_in_use`、`db_idle`
- `db_wait_count`、`db_wait_duration_ms`

## 完整部署命令

以下示例部署三个节点。数据库值必须替换成当前站点的实际配置，不使用目录挂载：

```bash
docker run -d --name=v2 \
  -e speedtest=0 \
  -e api_port=2333 \
  -e PANELTYPE=0 \
  -e usemysql=1 \
  -e downWithPanel=0 \
  -e MYSQLHOST="数据库IP" \
  -e MYSQLDBNAME="sspanel" \
  -e MYSQLUSR="数据库用户" \
  -e MYSQLPASSWD="数据库密码" \
  -e MYSQLPORT=3306 \
  -e node_id=37,38,39 \
  -e LOGLEVEL=info \
  --network=host \
  --restart=always \
  --ulimit nofile=131072:524288 \
  --memory="2g" \
  --memory-swap="2g" \
  --log-opt max-size=10m \
  --log-opt max-file=3 \
  sadno/v2litet:1.0
```

两个节点时只需将 `node_id` 改为对应的两个 ID。镜像不强制节点数量，但本测试分支建议一个容器最多三个节点。

如果需要测试10000总连接，建议至少4GB内存，并显式覆盖：

```bash
-e MAX_CONNECTIONS_TOTAL=10000 \
-e MAX_CONNECTIONS_PER_NODE=4000 \
--memory="4g" \
--memory-swap="4g"
```

10000仅用于压力测试，不是1.0默认值。

## 启动核对

确认版本和默认参数：

```bash
docker logs --tail=100 v2 2>&1 | grep -E 'nofile configured|backend build|configured nodes'
```

确认容器内进程FD限制：

```bash
docker exec v2 sh -c "grep -i 'open files' /proc/1/limits"
```

查看全局和每节点诊断：

```bash
docker logs --tail=5000 v2 2>&1 | grep -E 'memory diagnostics|node connection diagnostics' | tail -20
```

## 长期测试

按72小时、7天、30天三个阶段记录：

1. Docker内存、CPU和重启次数。
2. 各节点活动用户、当前连接、峰值和拒绝次数。
3. `global_active_connections` 是否与各节点记账数总和一致。
4. FD占用率是否持续增长或接近70%。
5. 数据库 `db_wait_count`、等待时间和慢查询是否持续增加。
6. 是否出现断流、连接超时、流量漏报、在线人数异常或节点互相影响。

不要在同一轮长期测试中同时修改连接策略、buffer、鉴权周期或流量上报逻辑，以免失去与8.4的可比性。

## 回滚

停止并删除测试容器后，使用原来的数据库和节点参数重新运行 `sadno/v2lite:8.4`。同一宿主机不能让新旧容器同时监听相同节点端口。

本文件只使用占位数据库信息，不得写入或提交真实密码、IP、SSH私钥或Docker凭据。
