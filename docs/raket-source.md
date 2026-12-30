# Raket TV 体育来源（历史归档，v0.1.45 起已下线）

2026-12-02 在 `https://rakettv.win/sports` 通过 DevTools 与独立 HTTP 请求验证。无需登录或 Cookie，未接入原站广告、聊天、投票、赔率、影视及 24/7 电视频道。

## 上游协议

全部元数据请求为 `POST /api/sports-stream`，JSON body，`Content-Type: application/json`，Referer 为原站 `/sports`。Go 的 `RAKET_UPSTREAM` 可配置来源地址，默认 `https://rakettv.win`。

| action | 参数 | 响应 |
| --- | --- | --- |
| `sportsonline-tabs` | 无 | `tabs[]`，附加体育分类 |
| `live` | `sportType`、`date`（毫秒时间戳） | `matches[]`、`warnings[]`，按日返回，无分页游标 |
| `detail` | `matchId`、`sportType`、`date` | `match`，包含状态和多条 `sources` |
| `stream` | `matchId`、`sportType`、`streamId`、`streamUrl`，重取用 `fresh: true` | `proxiedUrl`、`originalUrl` |
| `rbtv` / `sportsonline` | `matchId`、`home`、`away`、比赛时间 `date` | `streams[]`，可直接使用的已解析 HLS |

开赛时间是 Unix 毫秒时间戳，Go 输出 UTC RFC3339，UI 按设备当地时间显示。赛事 ID 作为字符串保留，避免大整数精度丢失。没有比分时保持缺失；活动类型使用完整标题，不制造主客队。

状态为 `live / upcoming / ended`，分别映射为直播中、即将开始、已结束。首页及直播只显示 `live`，赛程显示 `live` 与 `upcoming`；当前未验证到可用回放，回放返回空列表。结束状态会传到播放器。

## 分类与焦点

Raket 独立展示中文体育分类：基础分类为全部、足球、篮球、板球、摩托车赛、F1，附加分类来自 tabs，与已确认的体育 ID 映射。网球/斯诺克对应应用公共分类 3/19；没有原站依据的“热门”不返回全部数据充数。

分类栏保持单行并可横向滚动，左右键移动焦点、确认切换；上下进入来源或卡片，左边界返回侧栏。鼠标悬停同步焦点，滚轮可横向浏览分类。切回其他来源时，专属分类重置为全部，公共分类保留。分类异步响应不刷新卡片或抢焦点；类别状态随现有 Android 状态保存。

“全部来源”仍使用原有公共分类，通过四个独立请求呈现，Raket 不阻塞其他来源。各来源独立连接池，元数据使用现有 30 秒缓存、过期后台刷新及有界去重请求；日期参与缓存键，同日列表在 Go 分页，每页不重新抓全表。直播 URL 不走元数据缓存。

## 播放验证与限制

确认 Socolive/Cola 线路为 HLS，片段为 MPEG-TS，720p H.264 + AAC。部分线路随后返回 403（Stream unavailable），因此开播时补充原站 RBTV HLS 并优先显示，换源可重取最新地址。RBTV 等补充端点返回的 HLS 直接使用；列表中的 Socolive/Cola 用 stream action 解析。仅把来源实际提供的 `https://stream.rakettv.win` HLS 交给播放器；FLV 与 iframe 暂不接入。

浏览器优先使用 hls.js，避免来源清单的 Content-Type 与内容不符导致原生媒体嗅探失败；Android 继续用 Media3。实测应用预览中 RBTV 体育直播出现首帧并推进。中文只翻译分类，队名与解说名保留原站名称。浏览器和媒体探测不代表已通过 Android 6 真机验证。
