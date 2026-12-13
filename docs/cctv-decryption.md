# 央视直播解密

央视直播接口返回的是 HLS `hls_cdrm` 线路。视频分片仍然是 MPEG-TS，但 H.264 slice 的部分字节经过稀疏加密。应用的 Go 媒体代理在把分片交给 Media3 之前完成还原，TS 包数量和每包 188 字节的布局保持不变。

实现参考了 [fu1323/cctv-wasm-reverse](https://github.com/fu1323/cctv-wasm-reverse)（核对版本 `841a3f9f155883f983967cda0f79a8444c9f3d71`），当前支持直播 SPS 中标记的 Mode 0、Mode 1、Mode 2 和 Mode 3：

- Mode 0 直接透传明文；
- Mode 1 使用 16 轮 TEA 和固定 80 字节步长；
- Mode 2 按 slice 类型选择 KeeLoq 或 TEA，并使用动态步长；
- Mode 3 先还原密钥，再按 slice 类型选择 KeeLoq 或 TEA，并使用动态步长。

视频 PID 优先从分片中的 PAT/PMT 查找 H.264 `stream_type=0x1b`，查不到时兼容旧线路的 `0x100`。解密前会移除加密层添加的防起始码字节，解密后按原 TS 包的 adaptation field 腾出空间，并同步更新有长度的 PES 头。

媒体代理会在 TS 响应上附加诊断头，便于确认实际线路是否真的经过解密：

`X-CCTV-Video-PID`、`X-CCTV-Mode`、`X-CCTV-Video-NALs`、`X-CCTV-Decrypted-NALs`、`X-CCTV-TEA-Blocks`、`X-CCTV-KeeLoq-Blocks` 和 `X-CCTV-Outer-Escape-Bytes`。

验证时应使用同一条央视线路的真实分片，并检查解密后的 TS 能被 FFmpeg 严格解码。仓库附带的 Mode 1、Mode 2 样本以及 2026 年 12 月 13 日抓取的 CCTV-5 真实分片均已通过该检查；这证明解密和 TS 写回与参考工具一致，仍需在 117 的最终 Media3 链路上确认画面表现。

2026 年 12 月 13 日的实测分片为 1,095,852 字节，SHA-256 为 `4b977445a9894202b19900a9c002204a80638ebb66fa681c4499efc270301075`。它识别为视频 PID `0x100`、Mode 2，含 100 个视频 PES 和 100 个解密 slice；Go 输出与参考 Python 工具逐字节一致，输出 SHA-256 为 `6396c3f9acc412d93c0c0c8b44e6f35c92c5994d2bdc76e537d405fa460eb531`，FFmpeg 严格解码通过。
