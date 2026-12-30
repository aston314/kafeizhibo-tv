package cc.kafeizhibo.tv;

import java.net.URI;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;

final class UpdatePolicy {
    static final String MANIFEST_URL = "https://github.com/aston314/kafeizhibo-tv/releases/latest/download/update.json";
    static final String[] BUILTIN_PROXIES = {"https://gh-proxy.com/", "https://v4.gh-proxy.org/",
            "https://gh-proxy.org/", "https://ghfast.top/"};
    static final long MAX_APK_BYTES = 100L * 1024 * 1024;
    static final long CHECK_INTERVAL = 60L * 60 * 1000;
    static final long APK_RETENTION = 24L * 60 * 60 * 1000;

    // Old private settings stored IDs a,b,c. Preserve a/c preference, replace
    // the retired ghproxy.net (b) with the next approved mirror.
    static String legacyPreferredProxy(String value) {
        if (value == null) return null;
        if (value.trim().isEmpty() || "direct".equals(value)) return "";
        String[] ids = value.split(",");
        if (ids.length != 3 || new HashSet<>(Arrays.asList(ids)).size() != 3
                || !Arrays.asList(ids).containsAll(Arrays.asList("a", "b", "c"))) return null;
        return "a".equals(ids[0]) ? BUILTIN_PROXIES[3] : "c".equals(ids[0]) ? BUILTIN_PROXIES[0] : BUILTIN_PROXIES[1];
    }

    static String[] sources(String origin, String selected) {
        List<String> result = new ArrayList<>();
        if (selected != null && selected.isEmpty()) return new String[]{origin};
        if (selected != null && Arrays.asList(BUILTIN_PROXIES).contains(selected)) result.add(selected + origin);
        for (String proxy : BUILTIN_PROXIES) if (!result.contains(proxy + origin)) result.add(proxy + origin);
        result.add(origin);
        return result.toArray(new String[0]);
    }

    static boolean automaticCheckDue(long now, long last) {
        return last <= 0 || last > now || now - last >= CHECK_INTERVAL;
    }
    static boolean compatibleUpdate(int code, int minSdk, int installed, int device) {
        return code > installed && minSdk <= device;
    }
    static boolean acceptsCatalog(int candidate, int installed, int known, int fence, boolean direct) {
        if (candidate < installed) return false;
        return direct || candidate >= known && (candidate == known || candidate > fence);
    }
    static int nextRollbackFence(int fence, int known, int candidate, boolean direct) {
        if (direct && candidate < known) return Math.max(fence, known);
        return candidate >= fence ? 0 : fence;
    }

    static void validateManifest(String packageName, int code, String name, int minSdk, long bytes,
                                 String sha256, String download, String installedPackage, int installedCode,
                                 String installedName) {
        if (code < installedCode || code == installedCode && !installedName.equals(name))
            throw new IllegalArgumentException("更新信息尚未刷新或版本不一致，请稍后重试");
        if (!installedPackage.equals(packageName) || code <= 0 || name == null
                || !name.matches("[0-9]+\\.[0-9]+\\.[0-9]+(?:[-+][A-Za-z0-9.-]+)?")
                || minSdk < 23 || bytes <= 0 || bytes > MAX_APK_BYTES
                || sha256 == null || !sha256.matches("[a-fA-F0-9]{64}"))
            throw new IllegalArgumentException("版本信息不完整或与当前应用不匹配");
        URI uri = URI.create(download);
        String expectedPath = "/aston314/kafeizhibo-tv/releases/download/v" + name + "/sports-live-tv-" + name + ".apk";
        if (!"https".equals(uri.getScheme()) || !"github.com".equals(uri.getHost())
                || uri.getRawUserInfo() != null || uri.getPort() != -1
                || uri.getRawQuery() != null || uri.getRawFragment() != null
                || !expectedPath.equals(uri.getRawPath()))
            throw new IllegalArgumentException("安装包地址不是球赛直播的正式发行文件");
    }

    static boolean matchingArchive(String installedPackage, int installedCode, String archivePackage,
                                   int archiveCode, String archiveName, int expectedCode, String expectedName,
                                   String[] installedSigners, String[] archiveSigners) {
        if (!installedPackage.equals(archivePackage) || archiveCode <= installedCode
                || archiveCode != expectedCode || !expectedName.equals(archiveName)
                || installedSigners == null || archiveSigners == null
                || installedSigners.length == 0 || installedSigners.length != archiveSigners.length) return false;
        String[] left = installedSigners.clone(), right = archiveSigners.clone();
        Arrays.sort(left);
        Arrays.sort(right);
        return Arrays.equals(left, right);
    }

    static String hex(byte[] bytes) {
        StringBuilder result = new StringBuilder(bytes.length * 2);
        for (byte value : bytes) result.append(String.format(Locale.ROOT, "%02x", value & 255));
        return result.toString();
    }

    private UpdatePolicy() { }
}
