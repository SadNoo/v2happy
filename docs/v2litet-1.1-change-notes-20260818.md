# v2litet 1.1 变更说明

## 定位

- 镜像：`sadno/v2litet:1.1`
- 基线：`sadno/v2litet:1.0`
- 用途：最多三个节点共用一个容器的多节点测试。

## 变更

镜像增加两个可覆盖的MySQL默认值：

```text
MYSQLDBNAME=sspanel
MYSQLUSR=root
```

默认部署可省略`MYSQLDBNAME`和`MYSQLUSR`。不同数据库配置可以继续通过运行参数覆盖：

```bash
-e MYSQLDBNAME="其他数据库名" \
-e MYSQLUSR="其他数据库用户"
```

数据库密码没有写入镜像，`MYSQLPASSWD`仍由运行时提供。本版本没有修改1.0的三层连接保护、FD诊断、数据库池、同步错峰、鉴权、流量或上报逻辑。
