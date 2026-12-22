# 央视频高清优先

支持电视接口的现有频道先显示「央视频高清」，再显示「央视原线路」。
初次播放选择第一个；高清错误保留重试、遥控器换源。原播放端点兼容保留。
没有对应电视接口编号的 CCTV-6、CCTV-4 欧洲、美洲保留原线路，
不替换成其他频道。接口的画质名称不作为分辨率依据，使用播放器实测值。

Go 适配器参考 `funwukong/ysp-live` 的电视接口，
固定提交 `af5070bd94713fe80d6baa0e8ced34848a7f5cbf`。
仅实现安装自身会话的初始化、设备注册、心跳、画质列表、取址；
没有引入 Python、设备池、身份轮换、手机回退或网页视频解密。
Android 提供实际 Build 和显示参数；浏览器预览如实标为预览设备。
不复用其他设备的会话或状态，不在拒绝访问后替换身份重试。

安装随机标识与设备资料保存在应用私有目录 `cctv-device.json`；
Go 参数 `-data-dir` 由 Android 的 `getFilesDir()` 提供。
会话和播放凭据仅在 Go 内存，媒体地址不持久化或写日志。
控制请求每步最多六秒，整体最多二十秒，串行控制请求可取消；
取址缓存一分钟，数量不超过已支持频道数。仅播放活跃时定期心跳。

主要控制接口都是 POST：

- `ytpaddr.cctv.cn`：`/gsnw/api/app/start/v1/01`、
  `/gsnw/api/live/v1/01`、`/gsnw/api/live/v1/02`
- `ytpcloudws.cctv.cn`：`/cloudps/wssapi/device/v2/get`、`register`
- `ytpdata.cctv.cn`：`/das/app/data/message/single`
- `ytpvdn.cctv.cn`：`/cctvmobileinf/rest/cctv/videoliveUrl/getstream`

普通高清 HLS 经本地媒体会话转发，保持匹配的播放头、Range/206，
不进入原线路的视频变换。凭据只在同一个媒体来源内使用。
保留地址服务返回的协议；HTTP 仅允许普通高清流的央视 `.cctv.cn`
媒体主机，原线路继续要求 HTTPS，控制接口也始终使用 HTTPS。
浏览器保留 HTML5/hls.js，Android 保留 Media3。

2026-12-15 接入前，参考实现曾验证 CCTV-5、CCTV-5+、CCTV-13 短时播放；
该结果不是 Go 接入、全频道或 Android 6 的实播证据。
本次新增频道由用户实测，没有据此声称全台可播。

Go 接入后对 CCTV-13 做了一次链路检查：取址约 1.39 秒，
播放列表 200、首个媒体分片 200（约 6 MB），合计约 1.81 秒。
这一检查没有验证原生画面、全频道、长时间稳定性或 Android 6。
自动化回归覆盖首选顺序、同设备会话、并发合并、取消、缓存失效重取、
拒绝访问、Range/206、旧线路兼容、跨域凭据隔离和 Media3 URL 交接。

## 卫视直播

卫视没有可用的电视端 `Live...` 编号，不能复用上面的电视取址接口。
卫视改用央视频 App 播放接口，以频道 `pid/cnlid` 取 HLS 地址；
Go 负责生成请求签名、校验返回地址属于央视频域名，再通过本地 HLS
会话转发播放列表和分片，播放头只随对应媒体会话传递。

频道表来自 `yangshipin.js` 的央视频 PC 频道目录解析逻辑，打包快照位于
`core/internal/server/yangshipin_weishi.json`。2026-12-16 的官方目录列出
26 个卫视频道；10-31 的旧 JSON 中有 33 个，其中部分频道已下架或
`cnlid` 已更新。用户提供的 App 取流实现可用来生成地址，不能单凭地址
判定播放器已成功播放。开发机对 CDN 的播放列表请求返回 HTTP 403，
所以最终可播性要在 117 上用正式 APK 验证。
