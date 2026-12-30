package cc.kafeizhibo.tv;

import java.io.IOException;
import java.io.InputStream;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;

/** A route's recent success only changes priority, never the allowed route set. */
final class UpdateRoutes {
    static final int FIRST_BYTE_MS = 5000;
    static final int MANIFEST_MS = 10000;
    static final int PROBE_BYTES = 32 * 1024;
    static final int LOW_SPEED_WINDOW_MS = 10000;
    static final long MIN_BYTES_PER_SECOND = 16 * 1024;
    static final long ROUTE_MEMORY_MS = 24L * 60 * 60 * 1000;

    // A custom saved choice is allowed; a remembered service is only valid
    // if it still belongs to the current configured chain.
    static String recent(String prefix, long timestamp, long now, String selected) {
        if (timestamp <= 0 || now < timestamp || now - timestamp >= ROUTE_MEMORY_MS) return "";
        for (String source : UpdatePolicy.sources("origin", selected))
            if (!prefix.isEmpty() && (prefix + "origin").equals(source)) return prefix;
        return "";
    }

    static String prefix(String origin, String source) {
        if (source.equals(origin) || !source.endsWith(origin)) return "";
        return source.substring(0, source.length() - origin.length());
    }

    /** Explicit proxy or recent verified proxy first; groups of two, direct alone last. */
    static List<List<String>> batches(String origin, String selected, String recent) {
        List<List<String>> result = new ArrayList<>();
        List<String> others = new ArrayList<>();
        String[] chain = UpdatePolicy.sources(origin, selected);
        String priority = selected != null && !selected.isEmpty() ? selected
                : selected == null ? recent : "";
        for (String source : chain) {
            if (source.equals(origin)) continue;
            if (!priority.isEmpty() && (priority + origin).equals(source)) result.add(Arrays.asList(source));
            else if (!others.contains(source)) others.add(source);
        }
        for (int i = 0; i < others.size(); i += 2)
            result.add(new ArrayList<>(others.subList(i, Math.min(i + 2, others.size()))));
        result.add(Arrays.asList(origin));
        return result;
    }

    static boolean directOrPreferred(String origin, String selected, String recent, String source) {
        return source.equals(origin) || (selected != null && !selected.isEmpty() && source.equals(selected + origin))
                || selected == null && !recent.isEmpty() && source.equals(recent + origin);
    }

    /** Validate only a bounded real APK body; the full archive is independently checked. */
    static void requireApkPrefix(InputStream stream, long bytes) throws IOException {
        int expected = (int) Math.min(bytes, PROBE_BYTES);
        if (expected < 4) throw new IOException("安装包大小不匹配");
        byte[] prefix = new byte[expected];
        int total = 0;
        while (total < expected) {
            int n = stream.read(prefix, total, expected - total);
            if (n <= 0) throw new IOException("更新线路未返回完整探测数据");
            total += n;
        }
        if (prefix[0] != 'P' || prefix[1] != 'K' || prefix[2] != 3 || prefix[3] != 4)
            throw new IOException("更新线路没有返回安装包数据");
    }

    /** Clock injected for deterministic low-speed testing; no rate threshold until a complete window. */
    static final class SpeedWindow {
        private long started = -1, baseline;
        void received(long bytes, long now) throws IOException {
            if (started < 0 || now < started) { started = now; baseline = bytes; return; }
            long elapsed = now - started;
            if (elapsed < LOW_SPEED_WINDOW_MS) return;
            long delta = bytes - baseline;
            if (delta * 1000L < MIN_BYTES_PER_SECOND * elapsed)
                throw new IOException("更新线路持续低速，正在切换线路");
            started = now; baseline = bytes;
        }
    }
}
