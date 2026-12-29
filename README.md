# 海康 ISAPI 门禁只读连接器

ThingsPanel 服务连接器，可直连支持对应 ISAPI 资源的海康门禁设备，读取门参数和历史门禁事件。当前实现只提供读取功能，不包含开门、锁控、人员或卡片管理、视频图像读取和事件订阅配置。

## 支持范围

|能力|状态|说明|
|---|---|---|
|接入方式|已实现|通过 HTTP 或 HTTPS 直连，使用 HTTP Digest 认证|
|门点发现|已实现|填写已确认的 door ID，连接器读取门参数并返回可绑定点位|
|门点参数|已实现|读取门编号、设备返回的门名称和 `magneticType` 配置|
|历史门禁事件|已实现|查询 `major=5`、`minor=0` 的事件，按页读取并去重|
|事件摘要|已实现|上报查询窗口内事件数及最近事件类型，具体业务解释需用目标设备样本核对|
|实时门状态|未实现|`magneticType` 是配置字段，不能代表门磁实时状态|
|人员、卡号、图片、人脸|不采集|响应中的这些个人字段不会进入遥测|
|写入或远程开门|未实现|连接器没有对应下行操作|
|设备兼容范围|待现场核对|接口、字段和事件能力随设备型号及固件变化|

海康官方 ISAPI 入口要求按设备系列或型号查找对应开发指南，并提示开发资料受材料许可协议限制。[海康 ISAPI 开发资料入口](https://tpp.hikvision.com/download/)；[门禁控制器用户手册](https://www.hikvision.com/content/dam/hikvision/products/S000000001/S000000080/S000000108/S000000109/OFR000143/M000044679/User_Manual/UD17326B-D_Access-Controller_User-Manual_V2.1_20221124.PDF)。门参数路径也见[公开的 ISAPI General Application 指南摘录](https://raw.githubusercontent.com/loozhengyuan/hikvision-sdk/master/resources/isapi.pdf#page=573)，历史事件请求字段可参考[公开的 AcsEvent 接口说明](https://github.com/uchkunr/hikvision-best-practices/blob/master/docs/access-control/events.md)。后两项是公开镜像资料。请以现场型号对应的海康资料和实际响应为准。

## 配置与安装

连接器以 ThingsPanel SDK 服务模式运行。平台运行环境需提供连接器服务标识、实例标识、平台后端地址、托管运行身份和 MQTT broker。服务清单和容器构建文件为样例，镜像地址及摘要需按目标环境生成和替换。

接入点表单字段如下。

|字段|必填|说明|
|---|---|---|
|`base_url`|是|设备 HTTP(S) 根地址，例如 `https://192.0.2.10`。不要附加账号密码|
|`username`|是|设备专用只读账号|
|`password`|是|设备账号密码，由接入点凭据配置提供|
|`door_ids`|是|已确认的门编号，逗号分隔，例如 `1,2`|
|`poll_seconds`|否|采集间隔，默认 30 秒，范围 10–3600 秒|
|`lookback_seconds`|否|每轮历史补查窗口，默认 300 秒，范围 30–86400 秒|
|`timeout_ms`|否|单次 HTTP 请求超时，默认 8000 毫秒，范围 500–60000 毫秒|

发现过程会对每个配置编号读取 `GET /ISAPI/AccessControl/Door/param/{doorID}?format=json`。设备不支持该路径、编号无效或请求失败时，发现会返回错误。

## 使用示例

独立 JSON Lines 模式可用于受控诊断。生产凭据应由安全环境注入。

```sh
export HIKVISION_URL='https://设备地址'
export HIKVISION_USERNAME='只读账号'
export HIKVISION_PASSWORD='从安全环境注入'
export HIKVISION_DOOR_IDS='1,2'
go run . -interval 30s -lookback 5m
```

每轮输出一条 JSON 记录。ThingsPanel 服务模式在平台注入 `CONNECTOR_SERVICE_IDENTIFIER` 后启动，设备凭据从接入点读取。绑定完成后，连接器通过绑定设备的 MQTT 凭据发布遥测。

## 遥测字段

|字段|类型|含义|
|---|---|---|
|`reachable`|布尔|本轮门参数和历史事件查询成功时为 `true`|
|`door_id`|字符串|设备返回的 door ID|
|`door_name`|字符串|设备返回的门名称，设备未提供时省略|
|`magnetic_type`|字符串|门参数里的配置值，不是当前门磁状态|
|`event_count`|整数|本轮补查窗口内属于该门的历史事件数量|
|`last_event_time`|字符串|最近遍历到的事件时间，设备未提供时省略|
|`last_event_major`|整数|最近事件 major 类型|
|`last_event_minor`|整数|最近事件 minor 类型|
|`last_event_serial_no`|整数|设备返回非零序号时上报|

事件响应只提取时间、门编号、major/minor 和序号。姓名、卡号、图片地址及其他个人字段不会进入 MQTT payload。读取失败时会发布离线状态，失败响应正文不会写入遥测。

## 安全说明

- 为连接器创建权限尽量小的设备账号，只开放门参数和历史事件读取权限。
- HTTPS 默认使用系统证书验证。自签名证书应通过受信任 CA 配置，保持证书验证开启。
- 不要把设备账号、平台托管身份或 MQTT 凭据写入镜像、安装样例、日志或版本库。
- 历史查询按 lookback 窗口重复补查，单轮分页会去重。当前没有持久化游标，重启后不能保证补齐窗口之外的记录。
- 仅部署在已授权且能够访问设备的隔离网络。平台运行身份和设备登录凭据由各自系统管理。

## 限制

1. 尚未在指定海康型号和固件上联调，设备可能不支持相同接口、JSON 格式或查询条件。
2. 门编号由接入人员填写，当前没有设备门点自动枚举接口。
3. `major=5`、`minor=0` 的查询结果和事件类型映射需通过目标设备样本核对。
4. 查询窗口之外的旧事件不会补齐，也没有跨进程持久游标。
5. 没有已核实的实时门开闭读取方式，连接成功只说明本轮 HTTP 读取成功。
6. 镜像、签名目录和平台安装验收需在目标部署环境完成。

## 排障

|现象|检查方向|
|---|---|
|HTTP 401 或 Digest 认证失败|检查账号、密码、账号状态及读取权限|
|门参数 HTTP 404 或 ISAPI 错误|确认设备型号、固件、door ID 和对应资源路径|
|事件查询 HTTP 400 或空结果|确认设备事件查询能力、major/minor 条件、设备时间和补查窗口|
|TLS 证书错误|将设备证书链的 CA 加入运行环境信任库，保持校验开启|
|平台没有遥测|检查绑定关系、运行身份、绑定设备 MQTT 凭据、broker 连接和健康状态|
|事件看起来重复|核对设备是否稳定提供 `serialNo`，并检查查询窗口内的事件顺序|

## 测试

需要 Go 1.22 或更高版本。可运行以下纯软件检查。

```sh
go test -p 1 ./...
go test -p 1 -race ./...
go vet -p 1 ./...
go build -p 1 -o /tmp/hikvision-isapi-access .
```

测试用模拟 HTTP 响应覆盖 Digest 读取、分页、事件去重、发现、脱敏和配置处理。模拟测试不能证明现场设备兼容或授权状态。

## 许可证

本连接器新增代码采用 MIT，许可文本见随包提供的 `LICENSE`。第三方模块保留各自许可证。直接依赖包括 ThingsPanel Device Connector SDK `v1.1.0`、Eclipse Paho MQTT Go `v1.5.0` 和 `github.com/icholy/digest v0.1.22`。Digest 项目采用 MIT，Eclipse Paho 使用 EPL-2.0 / EDL-1.0 双许可。开发时核对过 [`leiyun-studio/hikvision-isapi`](https://github.com/leiyun-studio/hikvision-isapi) `v0.1.0` 的公开功能范围和 MIT 声明，没有复制其代码、文档或样例。
