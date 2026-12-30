package cc.kafeizhibo.tv;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.Signature;
import android.net.Uri;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.provider.Settings;
import android.webkit.JavascriptInterface;
import androidx.core.content.FileProvider;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.InputStream;
import java.io.IOException;
import java.net.HttpURLConnection;
import java.util.ArrayList;
import java.util.List;
import java.util.Collections;
import java.security.MessageDigest;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicInteger;
import org.json.JSONObject;

final class AppUpdater {
    interface Host {
        boolean foreground();
        boolean trusted();
        void allowPrompt(PromptCheck result);
        void openSettings();
        void restoreFocus();
    }
    interface PromptCheck { void result(boolean allowed); }
    private final Host host;
    private final Activity activity;
    private final Handler main = new Handler(Looper.getMainLooper());
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private final AtomicInteger generation = new AtomicInteger();
    private final SharedPreferences preferences;
    private final File directory;
    private final File partial;
    private final File apk;
    private final UpdateTransport transport = new UpdateTransport("SportsLiveTV/" + BuildConfig.VERSION_NAME);
    private volatile String snapshot = "{}";
    private volatile String state = "idle";
    private volatile String message = "可手动检查更新";
    private volatile long downloaded;
    private volatile Manifest latest;
    private volatile boolean destroyed;
    private volatile boolean checking;
    private volatile boolean downloading;
    private boolean waitingPermission;
    private String selectedProxy;
    private boolean started, promptAllowed, promptCheckPending;
    private int verifiedCode;
    private AlertDialog dialog;

    AppUpdater(Activity activity, Host host) {
        this.activity = activity; this.host = host;
        preferences = activity.getSharedPreferences("SportsLiveTvUpdates", Activity.MODE_PRIVATE);
        String mode = preferences.getString("update_route_mode", null);
        selectedProxy = "direct".equals(mode) ? "" : "auto".equals(mode) ? null
                : UpdatePolicy.legacyPreferredProxy(preferences.getString("proxy_order", null));
        directory = new File(activity.getCacheDir(), "app-updates");
        partial = new File(directory, "update.part");
        apk = new File(directory, "update.apk");
        try { latest = new Manifest(new JSONObject(preferences.getString("manifest", "{}")), activity.getPackageName()); }
        catch (Exception invalid) { latest = null; }
        if (hasCompatibleUpdate()) { state = "available"; message = "发现新版本 " + latest.name; }
        else if (latest != null) { state = latest.minSdk > Build.VERSION.SDK_INT ? "incompatible" : "current"; message = "已检查版本 " + latest.name; }
        publish();
    }

    private boolean hasCompatibleUpdate() {
        return !BuildConfig.DEBUG && latest != null && UpdatePolicy.compatibleUpdate(latest.code, latest.minSdk,
                BuildConfig.VERSION_CODE, Build.VERSION.SDK_INT);
    }

    final class Bridge {
        @JavascriptInterface public String getStatus() { return host.trusted() ? snapshot : "{}"; }
        @JavascriptInterface public void check() { main.post(() -> checkNow(true)); }
        @JavascriptInterface public void checkDue() { main.post(() -> { checkNow(false); maybePrompt(); }); }
        @JavascriptInterface public void setPromptAllowed(boolean allowed) { main.post(() -> {
            if (!host.trusted()) return;
            promptAllowed = allowed; maybePrompt();
        }); }
        @JavascriptInterface public void setDirectOnly(boolean direct) { main.post(() -> {
            if (!host.trusted() || checking || downloading || waitingPermission || "installing".equals(state)) return;
            selectedProxy = direct ? "" : null;
            preferences.edit().putString("update_route_mode", direct ? "direct" : "auto").apply();
            publish();
        }); }
        @JavascriptInterface public void download() { main.post(() -> beginDownload()); }
        @JavascriptInterface public void cancel() { main.post(() -> cancelDownload()); }
        @JavascriptInterface public void install() { main.post(() -> installReady()); }
    }

    private static final class Manifest {
        final int code;
        final int minSdk;
        final long bytes;
        final String name;
        final String sha256;
        final String url;
        final String notes;
        final JSONObject json;

        Manifest(JSONObject json, String installedPackage) throws Exception {
            this.json = json;
            if (json.getInt("schema") != 1) throw new IOException("不支持的更新清单格式");
            code = json.getInt("version_code");
            minSdk = json.getInt("min_sdk");
            bytes = json.getLong("size");
            name = json.getString("version_name");
            sha256 = json.getString("sha256").toLowerCase(java.util.Locale.ROOT);
            url = json.getString("download_url");
            notes = json.optString("release_notes", "");
            UpdatePolicy.validateManifest(json.getString("package_name"), code, name, minSdk, bytes,
                    sha256, url, installedPackage, BuildConfig.VERSION_CODE, BuildConfig.VERSION_NAME);
            if (notes.length() > 16000) throw new IOException("版本说明过长");
        }
    }

    void start() {
        if (destroyed) return;
        if (started) { checkNow(false); maybePrompt(); return; }
        started = true;
        worker.execute(() -> {
            directory.mkdirs(); partial.delete();
            if (apk.isFile() && System.currentTimeMillis() - apk.lastModified() > UpdatePolicy.APK_RETENTION) apk.delete();
        });
        checkNow(false);
    }

    private void checkNow(boolean manual) {
        if (destroyed || !started || !host.trusted() || !host.foreground() || checking || downloading
                || waitingPermission || "installing".equals(state) || dialog != null || promptCheckPending) return;
        if (BuildConfig.DEBUG) { state = "unsupported"; message = "调试版本不能覆盖安装正式版更新"; publish(); return; }
        long now = System.currentTimeMillis();
        if (!manual && !UpdatePolicy.automaticCheckDue(now, preferences.getLong("last_attempt", 0))) return;
        preferences.edit().putLong("last_attempt", now).apply();
        checking = true;
        state = "checking"; message = "正在检查更新服务…"; publish();
        int epoch = generation.incrementAndGet();
        String selected = selectedProxy;
        Manifest known = latest;
        int fence = preferences.getInt("rollback_fence", 0);
        worker.execute(() -> checkSources(epoch, selected, known, fence, manual, now));
    }

    private String recentRoute(String kind, String selected) {
        return UpdateRoutes.recent(preferences.getString("update_route_" + kind, ""),
                preferences.getLong("update_route_time_" + kind, 0), System.currentTimeMillis(), selected);
    }

    private void rememberRoute(String kind, String origin, String source, int epoch) throws IOException {
        ensureValid(epoch);
        preferences.edit().putString("update_route_" + kind, UpdateRoutes.prefix(origin, source))
                .putLong("update_route_time_" + kind, System.currentTimeMillis()).apply();
    }

    private void checkSources(int epoch, String selected, Manifest known, int fence, boolean manual, long now) {
        String origin = UpdatePolicy.MANIFEST_URL + "?check=" + now;
        String error = "暂时无法连接更新服务";
        Manifest found = null;
        boolean authoritative = false;
        int knownCode = known == null ? BuildConfig.VERSION_CODE : known.code;
        String recent = recentRoute("manifest", selected);
        UpdateTransport.Guard guard = () -> ensureValid(epoch);
        UpdateTransport.Work<Manifest> read = attempt -> {
            Manifest candidate = new Manifest(new JSONObject(readManifest(attempt)), activity.getPackageName());
            boolean direct = attempt.source.equals(origin);
            if (!UpdatePolicy.acceptsCatalog(candidate.code, BuildConfig.VERSION_CODE, knownCode, fence, direct))
                throw new IOException("更新镜像尚未刷新");
            if (known != null && candidate.code == known.code &&
                    (!candidate.name.equals(known.name) || candidate.bytes != known.bytes || !candidate.sha256.equals(known.sha256)
                            || candidate.minSdk != known.minSdk)) throw new IOException("同一版本的更新信息不一致");
            if (!direct && known != null && UpdatePolicy.compatibleUpdate(known.code, known.minSdk,
                    BuildConfig.VERSION_CODE, Build.VERSION.SDK_INT) && candidate.minSdk > Build.VERSION.SDK_INT)
                throw new IOException("需要官方直连确认版本兼容性");
            return candidate;
        };
        for (List<String> batch : UpdateRoutes.batches(origin, selected, recent)) {
            if (!valid(epoch)) return;
            routeStatus(epoch, batch.get(0).equals(origin) ? "正在通过 GitHub 直连检查更新…" : "正在检测可用更新线路…", false);
            try {
                List<UpdateTransport.Result<Manifest>> results;
                if (batch.size() == 1) results = Collections.singletonList(transport.request(batch.get(0), guard, UpdateRoutes.MANIFEST_MS, read));
                else results = transport.batch(batch, guard, UpdateRoutes.MANIFEST_MS, true, read);
                if (!results.isEmpty()) {
                    UpdateTransport.Result<Manifest> accepted = results.get(0);
                    rememberRoute("manifest", origin, accepted.source, epoch);
                    found = accepted.value; authoritative = accepted.source.equals(origin); break;
                }
            } catch (Exception failure) { if (!valid(epoch)) return; error = friendly(failure); }
        }
        final Manifest result = found;
        final boolean direct = authoritative;
        final String failure = ("".equals(selected) ? "GitHub 直连失败：" : "所有更新线路均失败（含 GitHub 直连）：") + error;
        post(() -> {
            if (!valid(epoch)) return;
            checking = false;
            if (result == null) {
                state = hasCompatibleUpdate() && verifiedCode == latest.code && apk.isFile() ? "ready" : hasCompatibleUpdate() ? "available" : "error";
                message = (hasCompatibleUpdate() ? "保留已发现的新版本 " + latest.name + "，" : "检查失败：") + failure;
            } else {
                latest = result;
                preferences.edit().putString("manifest", result.json.toString())
                        .putInt("rollback_fence", UpdatePolicy.nextRollbackFence(fence, knownCode, result.code, direct)).apply();
                if (result.minSdk > Build.VERSION.SDK_INT) {
                    state = "incompatible"; message = "新版本需要 Android " + result.minSdk + " 或更高版本";
                } else if (result.code > BuildConfig.VERSION_CODE) {
                    state = verifiedCode == result.code && apk.isFile() ? "ready" : "available";
                    message = "ready".equals(state) ? "安装包已验证，可安装更新" : "发现新版本 " + result.name;
                } else {
                    state = "current"; message = "当前已是最新版本（" + result.name + "）";
                }
            }
            publish();
            // Manual check already opens the dedicated settings result; don't interrupt it.
            if (!manual) maybePrompt();
        });
    }

    private void routeStatus(int epoch, String text, boolean download) {
        post(() -> {
            if (!valid(epoch) || (download ? !downloading : !checking)) return;
            if (download) downloaded = 0;
            message = text; publish();
        });
    }

    private String readManifest(UpdateTransport.Attempt attempt) throws Exception {
        HttpURLConnection request = attempt.open();
        try (InputStream input = attempt.stream(request); ByteArrayOutputStream output = new ByteArrayOutputStream()) {
            byte[] buffer = new byte[4096]; int count;
            while ((count = input.read(buffer)) != -1) {
                attempt.check();
                if (output.size() + count > 65536) throw new IOException("更新清单超过大小限制");
                output.write(buffer, 0, count);
            }
            attempt.check();
            return output.toString("UTF-8");
        }
    }

    private void checkPackageLength(HttpURLConnection request, long expected) throws IOException {
        String length = request.getHeaderField("Content-Length");
        if (length != null && Long.parseLong(length) != expected) throw new IOException("安装包大小不匹配");
    }

    private Boolean probePackage(UpdateTransport.Attempt attempt, Manifest target) throws Exception {
        HttpURLConnection request = attempt.open(); checkPackageLength(request, target.bytes);
        try (InputStream input = attempt.stream(request)) {
            try { UpdateRoutes.requireApkPrefix(input, target.bytes); }
            finally { attempt.endProbeResponse(); }
        }
        attempt.check(); return true;
    }

    private boolean canShowPrompt() {
        return !destroyed && host.foreground() && host.trusted() && promptAllowed && !checking && !downloading
                && !waitingPermission && dialog == null && !activity.isFinishing() && !activity.isDestroyed();
    }

    private void maybePrompt() {
        if (!hasCompatibleUpdate() || !"available".equals(state) || !canShowPrompt() || promptCheckPending
                || preferences.getBoolean("notified_" + latest.code, false)) return;
        Manifest target = latest; promptCheckPending = true;
        host.allowPrompt(allowed -> {
            promptCheckPending = false;
            if (!allowed || !canShowPrompt() || target != latest || !"available".equals(state)) return;
            AlertDialog next = new AlertDialog.Builder(activity).setTitle("发现新版本 " + target.name)
                    .setMessage(target.notes.isEmpty() ? "球赛直播有新版本可安装。" : target.notes)
                    .setNegativeButton("稍后", null).setPositiveButton("查看更新", (d, which) -> host.openSettings()).create();
            dialog = next;
            next.setOnShowListener(d -> next.getButton(AlertDialog.BUTTON_NEGATIVE).requestFocus());
            next.setOnDismissListener(d -> { if (dialog == next) dialog = null; if (!destroyed) host.restoreFocus(); });
            next.show();
            preferences.edit().putBoolean("notified_" + target.code, true).apply();
        });
    }

    boolean back() {
        if (dialog == null || !dialog.isShowing()) return false;
        dialog.dismiss(); return true;
    }

    private void beginDownload() {
        Manifest target = latest;
        if (destroyed || !host.trusted() || !host.foreground() || checking || downloading || waitingPermission || !hasCompatibleUpdate()) return;
        downloading = true;
        downloaded = 0;
        state = "downloading";
        message = "正在连接下载服务…";
        publish();
        int epoch = generation.incrementAndGet();
        String selected = selectedProxy;
        worker.execute(() -> downloadSources(target, selected, epoch));
    }

    private void downloadSources(Manifest target, String selected, int epoch) {
        String error = "下载服务暂时不可用";
        try {
            ensureValid(epoch); directory.mkdirs();
            if (apk.isFile()) {
                try {
                    if (System.currentTimeMillis() - apk.lastModified() <= UpdatePolicy.APK_RETENTION &&
                            apk.length() == target.bytes && hash(apk).equals(target.sha256)) {
                        verifyArchive(target, apk); ensureValid(epoch); completeDownload(target, epoch); return;
                    }
                } catch (Exception invalid) { ensureValid(epoch); }
            }
            apk.delete();
            String recent = recentRoute("apk", selected);
            UpdateTransport.Guard guard = () -> ensureValid(epoch);
            for (List<String> batch : UpdateRoutes.batches(target.url, selected, recent)) {
                ensureValid(epoch);
                List<String> sources = new ArrayList<>();
                if (batch.size() == 1 && UpdateRoutes.directOrPreferred(target.url, selected, recent, batch.get(0))) {
                    sources.add(batch.get(0));
                } else {
                    routeStatus(epoch, "正在检测可用下载线路…", true);
                    try {
                        List<UpdateTransport.Result<Boolean>> probed = transport.batch(batch, guard,
                                UpdateRoutes.FIRST_BYTE_MS, false, attempt -> probePackage(attempt, target));
                        for (UpdateTransport.Result<Boolean> item : probed) sources.add(item.source);
                    } catch (Exception failure) { ensureValid(epoch); error = friendly(failure); }
                }
                for (String source : sources) {
                    ensureValid(epoch); partial.delete();
                    routeStatus(epoch, source.equals(target.url) ? "正在通过 GitHub 直连下载安装包…" : "正在连接可用下载线路…", true);
                    try {
                        transport.request(source, guard, 0, attempt -> {
                            HttpURLConnection request = attempt.open(); checkPackageLength(request, target.bytes);
                            try (InputStream input = attempt.stream(request)) {
                                UpdateFiles.copyChecked(input, partial, target.bytes, target.sha256, new UpdateFiles.Monitor() {
                                    private long lastProgress;
                                    private final UpdateRoutes.SpeedWindow speed = new UpdateRoutes.SpeedWindow();
                                    @Override public void check() throws IOException { attempt.check(); }
                                    @Override public void progress(long bytes) throws IOException {
                                        long now = SystemClock.elapsedRealtime(); speed.received(bytes, now);
                                        if (now - lastProgress >= 350 || bytes == target.bytes) {
                                            lastProgress = now;
                                            post(() -> {
                                                if (!valid(epoch) || !downloading) return;
                                                downloaded = bytes;
                                                message = String.format(java.util.Locale.ROOT, "已下载 %.1f / %.1f MB · %d%%", bytes / 1048576.0, target.bytes / 1048576.0, bytes * 100 / target.bytes);
                                                publish();
                                            });
                                        }
                                    }
                                });
                            }
                            ensureValid(epoch); verifyArchive(target, partial); return true;
                        });
                        ensureValid(epoch);
                        if (!partial.renameTo(apk)) throw new IOException("无法保存已验证的安装包");
                        rememberRoute("apk", target.url, source, epoch);
                        completeDownload(target, epoch); return;
                    } catch (Exception failure) { partial.delete(); ensureValid(epoch); error = friendly(failure); }
                }
            }
            throw new IOException(error);
        } catch (Exception failure) {
            partial.delete(); apk.delete();
            final String text = ("".equals(selected) ? "GitHub 直连失败：" : "所有下载线路均失败（含 GitHub 直连）：") + friendly(failure);
            post(() -> {
                if (!valid(epoch)) return;
                downloading = false; state = "error"; message = "下载失败，请稍后重试：" + text; publish();
            });
        }
    }

    private void completeDownload(Manifest target, int epoch) {
        post(() -> {
            if (!valid(epoch)) return;
            downloading = false; downloaded = target.bytes; latest = target; verifiedCode = target.code;
            state = "ready"; message = "安装包已验证，可安装更新"; publish();
            // Explicit download gesture is separate from the system installation gesture.
        });
    }

    private void installReady() {
        Manifest target = latest;
        if (destroyed || !host.trusted() || !host.foreground() || target == null || !apk.isFile() || !"ready".equals(state)) return;
        try {
            if (apk.length() != target.bytes || !hash(apk).equals(target.sha256))
                throw new IOException("安装包完整性复核失败");
            verifyArchive(target, apk);
            if (Build.VERSION.SDK_INT >= 26 && !activity.getPackageManager().canRequestPackageInstalls()) {
                waitingPermission = true;
                state = "ready";
                message = "请允许球赛直播安装未知应用，然后返回继续";
                publish();
                activity.startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:" + activity.getPackageName())));
                return;
            }
            Uri uri = FileProvider.getUriForFile(activity, activity.getPackageName() + ".updates", apk);
            Intent install = new Intent(Intent.ACTION_VIEW);
            install.setDataAndType(uri, "application/vnd.android.package-archive");
            install.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
            activity.startActivity(install);
            state = "installing";
            message = "已交给 Android 安装器，请按屏幕提示完成更新";
            publish();
        } catch (Exception failure) {
            state = "error";
            message = "无法安装更新：" + friendly(failure);
            publish();
        }
    }

    void resume() {
        if (destroyed) return;
        if (waitingPermission) {
            waitingPermission = false;
            if (Build.VERSION.SDK_INT >= 26 && activity.getPackageManager().canRequestPackageInstalls()) installReady();
            else { state = "ready"; message = "安装权限未开启，可再次点击安装更新"; publish(); }
            return;
        }
        if ("installing".equals(state)) { state = "ready"; message = "安装包已验证，可再次安装"; publish(); }
        main.post(() -> { checkNow(false); maybePrompt(); });
    }

    void pause() { promptAllowed = false; if (dialog != null) dialog.dismiss(); }

    private void cancelDownload() {
        if (!downloading) return;
        generation.incrementAndGet();
        transport.cancel();
        downloading = false; downloaded = 0;
        state = latest == null ? "idle" : "available";
        message = "已取消下载";
        publish();
    }

    private void verifyArchive(Manifest target, File file) throws Exception {
        PackageManager manager = activity.getPackageManager();
        int flags = Build.VERSION.SDK_INT >= 28 ? PackageManager.GET_SIGNING_CERTIFICATES : PackageManager.GET_SIGNATURES;
        PackageInfo archive = manager.getPackageArchiveInfo(file.getPath(), flags);
        PackageInfo installed = manager.getPackageInfo(activity.getPackageName(), flags);
        if (archive == null || !UpdatePolicy.matchingArchive(installed.packageName, installed.versionCode,
                archive.packageName, archive.versionCode, archive.versionName, target.code, target.name,
                signerHashes(installed), signerHashes(archive)))
            throw new IOException("APK 的应用、版本或签名不匹配，已停止安装");
        if (Build.VERSION.SDK_INT >= 24 && archive.applicationInfo != null
                && archive.applicationInfo.minSdkVersion > Build.VERSION.SDK_INT)
            throw new IOException("设备 Android 版本不满足安装要求");
    }

    private String[] signerHashes(PackageInfo info) throws Exception {
        Signature[] signatures;
        if (Build.VERSION.SDK_INT >= 28 && info.signingInfo != null) signatures = info.signingInfo.getApkContentsSigners();
        else signatures = info.signatures;
        if (signatures == null) return new String[0];
        String[] result = new String[signatures.length];
        for (int index = 0; index < signatures.length; index++)
            result[index] = UpdatePolicy.hex(MessageDigest.getInstance("SHA-256").digest(signatures[index].toByteArray()));
        return result;
    }

    private String hash(File file) throws Exception {
        MessageDigest digest = MessageDigest.getInstance("SHA-256");
        try (InputStream input = new FileInputStream(file)) {
            byte[] buffer = new byte[32768];
            int count;
            while ((count = input.read(buffer)) != -1) digest.update(buffer, 0, count);
        }
        return UpdatePolicy.hex(digest.digest());
    }

    private void publish() {
        try {
            JSONObject value = new JSONObject();
            value.put("supported", !BuildConfig.DEBUG);
            value.put("current_version", BuildConfig.VERSION_NAME);
            value.put("state", state);
            value.put("message", message);
            value.put("downloaded", downloaded);
            value.put("latest_version", latest == null ? "" : latest.name);
            value.put("latest_code", latest == null ? 0 : latest.code);
            value.put("size", latest == null ? 0 : latest.bytes);
            value.put("release_notes", latest == null ? "" : latest.notes);
            value.put("update_available", hasCompatibleUpdate());
            value.put("direct_only", "".equals(selectedProxy));
            snapshot = value.toString();
        } catch (Exception ignored) { }
    }

    private void post(Runnable action) { main.post(action); }
    private boolean valid(int epoch) { return !destroyed && generation.get() == epoch; }
    private void ensureValid(int epoch) throws IOException {
        if (!valid(epoch)) throw new IOException("更新操作已取消");
    }
    private String friendly(Exception error) {
        if (error instanceof java.net.SocketTimeoutException) return "连接超时";
        if (error instanceof java.net.UnknownHostException) return "无法解析更新服务地址";
        return error.getMessage() == null ? "网络或文件校验失败" : error.getMessage();
    }

    void destroy() {
        destroyed = true;
        generation.incrementAndGet();
        transport.shutdown();
        if (dialog != null) { dialog.dismiss(); dialog = null; }
        worker.shutdownNow();
    }
}
