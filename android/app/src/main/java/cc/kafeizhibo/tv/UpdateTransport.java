package cc.kafeizhibo.tv;

import java.io.FilterInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.SocketTimeoutException;
import java.net.URL;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ExecutorCompletionService;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.Future;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.ScheduledThreadPoolExecutor;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

/** Bounded, cancellable route requests, shared only by the native app updater. */
final class UpdateTransport {
    interface Guard { void check() throws IOException; }
    interface Work<T> { T run(Attempt attempt) throws Exception; }
    static final class Result<T> {
        final String source;
        final T value;
        Result(String source, T value) { this.source = source; this.value = value; }
    }
    private final String agent;
    private final Set<Attempt> active = Collections.newSetFromMap(new ConcurrentHashMap<Attempt, Boolean>());
    private final ThreadPoolExecutor probes = new ThreadPoolExecutor(2, 2, 15,
            TimeUnit.SECONDS, new LinkedBlockingQueue<Runnable>());
    private final ScheduledThreadPoolExecutor timers = new ScheduledThreadPoolExecutor(2);

    UpdateTransport(String agent) {
        this.agent = agent;
        probes.allowCoreThreadTimeOut(true);
        timers.setRemoveOnCancelPolicy(true);
        timers.setKeepAliveTime(15, TimeUnit.SECONDS);
        timers.allowCoreThreadTimeOut(true);
    }

    final class Attempt implements AutoCloseable {
        final String source;
        final Guard guard;
        final int totalMs;
        private volatile HttpURLConnection connection;
        private volatile boolean closed, timedOut;
        private boolean hasByte;
        private long start;
        private ScheduledFuture<?> firstTimer, totalTimer;

        Attempt(String source, Guard guard, int totalMs) {
            this.source = source; this.guard = guard; this.totalMs = totalMs;
        }
        void check() throws IOException {
            guard.check();
            if (timedOut) throw new SocketTimeoutException("更新线路响应超时");
            if (closed || Thread.currentThread().isInterrupted()) throw new IOException("更新操作已取消");
        }
        synchronized void start() throws IOException {
            check();
            active.add(this);
            start = System.nanoTime();
            firstTimer = timers.schedule(() -> timeout(true), UpdateRoutes.FIRST_BYTE_MS, TimeUnit.MILLISECONDS);
            if (totalMs > 0)
                totalTimer = timers.schedule(() -> timeout(false), totalMs, TimeUnit.MILLISECONDS);
            check();
        }
        private void timeout(boolean initial) {
            synchronized (this) {
                if (closed || initial && hasByte) return;
                timedOut = true;
            }
            disconnect();
        }
        private int firstBudget() throws IOException {
            check();
            long remaining = UpdateRoutes.FIRST_BYTE_MS - TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start);
            if (remaining <= 0) throw new SocketTimeoutException("更新线路响应超时");
            return (int) remaining;
        }
        private synchronized void firstByte() throws IOException {
            if (hasByte) return;
            firstBudget();
            hasByte = true;
            if (firstTimer != null) firstTimer.cancel(false);
            firstTimer = null;
        }
        private void disconnect() {
            HttpURLConnection request;
            synchronized (this) { request = connection; connection = null; }
            if (request != null) request.disconnect();
        }
        HttpURLConnection open() throws Exception {
            URL url = new URL(source);
            for (int redirect = 0; redirect < 6; redirect++) {
                int budget = firstBudget();
                if (!"https".equals(url.getProtocol()) || url.getUserInfo() != null) throw new IOException("更新连接必须使用 HTTPS");
                HttpURLConnection request = (HttpURLConnection) url.openConnection();
                synchronized (this) {
                    try { check(); }
                    catch (IOException error) { request.disconnect(); throw error; }
                    connection = request;
                }
                request.setConnectTimeout(budget); request.setReadTimeout(budget);
                request.setInstanceFollowRedirects(false); request.setUseCaches(false);
                request.setRequestProperty("Cache-Control", "no-cache");
                request.setRequestProperty("Accept-Encoding", "identity");
                request.setRequestProperty("User-Agent", agent);
                int code = request.getResponseCode();
                check();
                if (code >= 300 && code <= 399) {
                    String location = request.getHeaderField("Location");
                    disconnect();
                    if (location == null) throw new IOException("下载重定向缺少地址");
                    url = new URL(url, location); continue;
                }
                if (code != 200) throw new IOException("更新服务返回 HTTP " + code);
                request.setReadTimeout(UpdateRoutes.FIRST_BYTE_MS);
                return request;
            }
            throw new IOException("更新连接重定向次数过多");
        }
        InputStream stream(HttpURLConnection request) throws Exception {
            InputStream input = request.getInputStream();
            return new FilterInputStream(input) {
                @Override public int read(byte[] b, int off, int len) throws IOException {
                    check();
                    int n = in.read(b, off, len);
                    check();
                    if (n > 0) { firstByte(); }
                    return n;
                }
                @Override public int read() throws IOException {
                    check();
                    int n = in.read();
                    check();
                    if (n >= 0) { firstByte(); }
                    return n;
                }
            };
        }
        // Do not wait on a network stream from the UI cancellation handler.
        private boolean markClosed() {
            synchronized (this) {
                if (closed) return false;
                closed = true;
                if (firstTimer != null) firstTimer.cancel(false);
                if (totalTimer != null) totalTimer.cancel(false);
                active.remove(this);
                return true;
            }
        }
        void endProbeResponse() { disconnect(); }
        void closeAsync() {
            if (markClosed()) {
                try { timers.execute(this::disconnect); }
                catch (java.util.concurrent.RejectedExecutionException ignored) { disconnect(); }
            }
        }
        @Override public void close() {
            if (markClosed()) disconnect();
        }
    }

    <T> Result<T> request(String source, Guard guard, int totalMs, Work<T> work) throws Exception {
        try (Attempt attempt = new Attempt(source, guard, totalMs)) {
            attempt.start();
            T value = work.run(attempt);
            attempt.check();
            return new Result<>(source, value);
        }
    }

    /** Actual bounded body requests, never full APK downloads. Keep completion order; cancel losers. */
    <T> List<Result<T>> batch(List<String> routes, Guard guard, int totalMs,
                              boolean firstOnly, Work<T> work) throws Exception {
        if (routes.size() > 2 || routes.isEmpty() || totalMs <= 0)
            throw new IllegalArgumentException("bounded probe batch required");
        guard.check();
        List<Attempt> attempts = new ArrayList<>();
        List<Future<Result<T>>> futures = new ArrayList<>();
        List<Result<T>> results = new ArrayList<>();
        ExecutorCompletionService<Result<T>> completion = new ExecutorCompletionService<>(probes);
        long deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(totalMs + 500L);
        try {
            for (String route : routes) {
                Attempt attempt = new Attempt(route, guard, totalMs);
                attempts.add(attempt);
                futures.add(completion.submit(() -> {
                    try (Attempt a = attempt) {
                        a.start();
                        T value = work.run(a);
                        a.check();
                        return new Result<>(route, value);
                    }
                }));
            }
            for (int i = 0; i < futures.size(); i++) {
                guard.check();
                long remaining = deadline - System.nanoTime();
                if (remaining <= 0) break;
                Future<Result<T>> future = completion.poll(remaining, TimeUnit.NANOSECONDS);
                if (future == null) break;
                try {
                    results.add(future.get());
                    if (firstOnly) break;
                } catch (ExecutionException ignored) { /* A failed route is not a valid result. */ }
            }
            guard.check();
            return results;
        } finally {
            for (Future<Result<T>> future : futures) future.cancel(true);
            for (Attempt attempt : attempts) attempt.close();
        }
    }

    void cancel() {
        for (Attempt attempt : active) attempt.closeAsync();
    }
    void shutdown() {
        cancel();
        probes.shutdownNow(); timers.shutdown();
    }
}
