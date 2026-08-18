# v2lite 8.5 变更说明

## 定位

- 镜像：`sadno/v2lite:8.5`
- 基线：`sadno/v2lite:8.4`
- 用途：稳定单节点部署。

## 变更

镜像增加两个可覆盖的MySQL默认值：

```text
MYSQLDBNAME=sspanel
MYSQLUSR=root
```

因此使用默认库名和默认用户时，运行命令只需提供数据库地址和密码。任何部署仍可显式覆盖：

```bash
-e MYSQLDBNAME="其他数据库名" \
-e MYSQLUSR="其他数据库用户"
```

数据库密码没有写入镜像，`MYSQLPASSWD`仍由运行时提供。本版本没有修改鉴权、连接限制、流量、上报、数据库查询、VMess或Mux业务逻辑。
