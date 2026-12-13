# 独立赛事来源

顶部提供咖啡直播、嗨球直播和 Raket TV 三个独立入口，默认显示咖啡直播。应用不把来源请求合并成一个必须全部成功的请求；当前来源失败时，用户仍可直接切换到其他入口。积分榜保留为侧栏独立页面，不作为赛事来源。

每个来源有独立的上游连接池、元数据缓存、分页状态和重试状态。列表分页在 Go 层完成，保留同一来源的稳定顺序并去重；切页或切来源会取消 WebView 等待并忽略迟到响应。直播和回放地址不进入列表缓存。

## 嗨球直播

接口由浏览器 DevTools 于 2026-12-13 核验；Go 客户端使用与网页请求匹配的语言、Referer 和 Sec-Fetch 头。接口样例未包含用户凭据，读取赛事、详情和回放不需要登录。

- 分类：`GET /api/config`，从 `leagues` 生成联赛按钮，并保留全部、热门、足球、篮球筛选。
- 当前赛事和赛程：`GET /api/matches?tab=fixtures&view=list`，返回数组；`status` 为 `live` 或 `upcoming`，开赛时间使用毫秒时间戳 `ts`，队标来自 `home.logo` / `away.logo`。
- 录像列表：`GET /api/matches?tab=results&view=list`，仅展示 `hasReplay` 为真的赛事。
- 比赛详情：`GET /api/matches/{id}`，返回实时状态和 `signals`；录像线路单独取 `GET /api/matches/{id}/replays`。
- 播放：打开卡片时不向 UI 暴露签名媒体 URL；选择线路时由 Go 重新读取详情或回放接口，并返回新鲜的 HTTPS HLS 地址。线路不缓存。CDN 播放列表实测需要 `Accept-Language: zh-CN,zh;q=0.9`，Web HLS 和 Android Media3 都会带此请求头。
- 本次浏览器观察到赛程接口返回约 200 条、赛果接口返回 300 条；赛果接口分页上限与历史范围尚未确认，应用按已返回列表本地分页。

来源适配器保留未知字段为可选项，校验比赛 ID 和 HTTPS `.m3u8` 地址；播放媒体仍由 WebView HTML5 HLS 或 Android Media3 直接请求，Go 不代理视频分片。

## Raket TV

Raket 的独立分类和列表适配保留现有实现；其请求与咖啡直播、嗨球直播隔离。

## 咖啡直播

咖啡直播继续沿用现有赛事、赛程和回放接口适配；连接失败只影响咖啡直播入口。

## 积分榜

积分榜走独立 `/api/v2/standings?source=standings&leagueSlug=...` 接口和独立连接池。其数据源配置与赛事来源选择分离，移除赛事入口不会删除积分榜页面。
