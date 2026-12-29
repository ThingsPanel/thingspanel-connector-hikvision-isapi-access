# 海康 ISAPI 门禁连接器

ThingsPanel 服务连接器，用于发现已知门点、读取门参数和历史门禁事件，并可在逐项授权后发送受限门指令。当前版本不读取图像、人脸或卡片数据，不维护人员或权限。

## 支持范围

|能力|状态|说明|
|---|---|---|
|接入与发现|已实现|HTTP(S)、Digest 认证，按填写的门编号读取门参数并发现门点|
|历史事件|已实现|分页查询、门编号过滤、按事件序号或内容哈希去重，只提取时间及事件分类字段|
|门状态读取|已实现|可读取设备返回的工作模式、门锁继电器和门磁状态；需型号固件实际支持|
|开门、关门、常开、常闭、恢复受控|有条件支持|接入点显式开启后，逐条检查设备 capabilities，只发送设备声明支持的方法，并独立读回状态|
|设备兼容|待现场核对|ISAPI 资源及支持方法依型号和固件变化，未做真机验收|
|图像、人脸、人员、卡片|不采集|不请求或发布这些内容|

海康官方开发入口说明 ISAPI 指南按设备系列或型号提供，下载受材料许可协议限制，请取得与现场设备匹配的指南。[海康 ISAPI 开发资料入口](https://tpp.hikvision.com/download/)。海康网络 SDK 对门锁继电器、门状态和门磁状态给出了枚举定义。[海康工作状态结构说明](https://open.hikvision.com/hardware/v2/%E7%BB%93%E6%9E%84%E4%BD%93/NET_DVR_ACS_WORK_STATUS_V50.html)。门控制 capabilities、`RemoteControlDoor` XML 示例和状态 JSON 结构也可在[公开 ISAPI OpenAPI 镜像](https://github.com/openlab-red/hikvision-isapi-cli/blob/main/openapi.json)核对。镜像资料不能代替目标型号的官方指南和现场响应。

本连接器独立使用 Go 实现。核对过 [`leiyun-studio/hikvision-isapi`](https://github.com/leiyun-studio/hikvision-isapi)，页面显示其代码仓为 MIT，提供 Node.js 门禁 SDK；当前页面未显示发布版本。这里没有复制其源码、文档或样例。新增代码许可为 MIT，随包保留本项目的 `LICENSE`。依赖许可见许可证段落。

## 配置

接入点表单字段如下。

|字段|必填|说明|
|---|---|---|
|`base_url`|是|设备 HTTP(S) 根地址，例如 `https://192.0.2.10`，不要在 URL 中写账号密码|
|`username`、`password`|是|建议使用权限最小的设备账号|
|`door_ids`|是|已确认的门编号，逗号分隔，例如 `1,2`|
|`poll_seconds`|否|采集间隔，默认 30 秒，范围 10–3600 秒|
|`lookback_seconds`|否|历史补查窗口，默认 300 秒，范围 30–86400 秒|
|`timeout_ms`|否|HTTP 请求超时，默认 8000 毫秒，范围 500–60000 毫秒|
|`control_enabled`|否|远程控制授权开关，默认 `false`。只有完成授权和安全评估后才可设为 `true`|

平台连接器服务需提供 SDK 所需的服务标识、实例标识、后端地址、托管运行身份及 MQTT broker。镜像和部署清单中的地址或摘要需由部署环境确定。绑定设备凭据由平台注入。

发现时读取 `GET /ISAPI/AccessControl/Door/param/{doorID}?format=json`。状态读取使用 `GET /ISAPI/AccessControl/AcsWorkStatus?format=json`。历史事件通过 `POST /ISAPI/AccessControl/AcsEvent?format=json` 查询。

## 控制行为与安全

远程写入默认关闭。开启 `control_enabled` 后，连接器仍需从经过认证的平台绑定清单确认设备处于启用及激活状态，使用该绑定提供的实际 `device_number` 订阅专属 MQTT 主题。命令载荷不接受门编号、主机地址或额外参数，目标门只能来自绑定的 `remote_id`。

命令主题如下。

```text
plugin/hikvision-isapi-access/devices/command/<device_number>/<message_id>
```

消息示例如下。

```json
{"method":"alwaysOpen","params":{}}
```

支持的方法名为 `open`、`close`、`alwaysOpen`、`alwaysClose` 和 `resume`。每项操作都要先读取设备 capabilities，并且方法必须由目标设备明确列出。设备没有报告 capabilities、门号不在其范围、绑定不可验证或授权被撤销时，连接器拒绝发送。

HTTP 写入响应本身不作为成功凭据。连接器发送命令后再次读取 `AcsWorkStatus`，只有工作模式和继电器状态与目标操作吻合才发布成功回执。回执主题为 `devices/command/response/<message_id>`，成功载荷为 `{"result":0}`，失败载荷为 `{"result":1,"errcode":"not_confirmed"}`。网络故障或状态读回不确定均报告失败，不自动重试写入。重复 message ID 不会重复执行。若目标状态已经被独立读取确认，连接器不重复写入。

`open` 和 `close` 的确认依据是设备报告的门锁继电器状态，不等价于门扇实际移动。门磁状态仅在设备返回时上报。请在正式接入前评估门锁接线、疏散要求、运维流程及误操作风险。连接器不适合作为人身安全联锁或消防控制系统。

## 遥测字段

正常轮询会发布 `reachable`、`door_id`、`door_name`、`magnetic_type`、`event_count`，以及有值时的最近事件时间、major、minor 和序号。命令状态读回会发布：

|字段|含义|
|---|---|
|`door_status_code`、`door_status`|1 休眠，2 常开，3 常闭，4 受控|
|`door_lock_status_code`、`door_lock_status`|0 继电器正常关，1 正常开，2 短路报警，3 断路报警，4 异常报警|
|`magnetic_status_code`、`magnetic_status`|设备提供时的门磁状态，枚举含义同门锁继电器状态|

`magnetic_type` 是门参数配置，不是当前门磁读数。事件响应中姓名、卡号、图片地址等个人字段不会进入遥测。

## 本地模拟测试

需要 Go 1.22 或更高版本，以及本机 `mosquitto`、`mosquitto_pub`、`mosquitto_sub`。从模块目录运行：

## 排障

|现象|检查方向|
|---|---|
|发现或采集失败|检查型号支持的 ISAPI 路径、door ID、Digest 账号权限和设备网络|
|命令没有订阅|确认 `control_enabled=true`，平台绑定启用且激活，服务标识和 MQTT 绑定凭据有效|
|命令回执失败|核对目标设备 capabilities、门号范围、工作状态是否可读以及设备日志|
|遥测里没有门磁字段|设备可能未提供 `magneticStatus`，或该字段不在对应固件能力范围内|
|HTTPS 证书失败|在运行环境配置可信 CA，不要关闭证书校验|

## 许可证

本连接器代码按 MIT 许可提供。第三方组件保留各自许可。直接依赖为 ThingsPanel Device Connector SDK Go `v1.1.0`、Eclipse Paho MQTT Go `v1.5.0` 和 `github.com/icholy/digest v0.1.22`。Paho 使用 EPL-2.0 / EDL-1.0 双许可，digest 使用 MIT。SDK 下载模块中没有随包提供 LICENSE 文件，使用前应复核其上游许可。


## 授权门控与命令例子

接入点设置 `control_enabled=true`，使用已确认的绑定门编号，并为设备账号授予对应RemoteControl读取/写入权限。默认关闭。连接器先核对设备capabilities支持的命令与门号范围，再读取工作状态；已处于目标状态时不会重复写入。

发送到 `plugin/hikvision-isapi-access/devices/command/<平台device_number>/<message_id>`，以下方法的params均为空：

```json
{"method":"open","params":{}}
{"method":"close","params":{}}
{"method":"alwaysOpen","params":{}}
{"method":"alwaysClose","params":{}}
{"method":"resume","params":{}}
```

拒绝任意门号/URL、额外参数、保留消息、未授权或过期绑定。动作不排队、不自动重试；每台绑定串行执行，超时或读回不匹配返回失败。回执主题为 `devices/command/response/<message_id>`，result=0表示目标锁状态/模式被独立回读确认，不是人员通行或门扇物理运动证明。进程内重复ID重发已存结果，不再次PUT，最多4096条；去重不跨进程持久化，调用方不可跨重启重放控制。
