package cc.kafeizhibo.tv;

import android.content.Context;
import android.graphics.Color;
import android.os.Handler;
import android.os.Looper;
import android.view.LayoutInflater;
import android.view.View;
import android.webkit.JavascriptInterface;
import android.widget.FrameLayout;
import java.util.HashMap;
import java.util.Iterator;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

import androidx.media3.common.MediaItem;
import androidx.media3.common.PlaybackException;
import androidx.media3.common.Player;
import androidx.media3.common.VideoSize;
import androidx.media3.common.util.UnstableApi;
import androidx.media3.datasource.DefaultHttpDataSource;
import androidx.media3.exoplayer.ExoPlayer;
import androidx.media3.exoplayer.hls.HlsMediaSource;
import androidx.media3.ui.AspectRatioFrameLayout;
import androidx.media3.ui.PlayerView;
import org.json.JSONException;
import org.json.JSONObject;

/** Native HLS playback surface used by the Android shell. The WebView remains the control layer. */
@UnstableApi
final class NativePlayerController {
    interface Listener { void onPlaybackEvent(String event, String detail, int session); }

    private final Handler main = new Handler(Looper.getMainLooper());
    private final PlayerView playerView;
    private final Listener listener;
    private final AtomicInteger activeSession = new AtomicInteger();
    private ExoPlayer player;

    NativePlayerController(Context context, FrameLayout root, Listener listener) {
        this.listener = listener;
        playerView = (PlayerView) LayoutInflater.from(context)
                .inflate(R.layout.native_player, root, false);
        playerView.setUseController(false);
        playerView.setFocusable(false);
        playerView.setFocusableInTouchMode(false);
        playerView.setBackgroundColor(Color.BLACK);
        playerView.setResizeMode(AspectRatioFrameLayout.RESIZE_MODE_FIT);
        playerView.setShutterBackgroundColor(Color.BLACK);
        playerView.setKeepContentOnPlayerReset(false);
        playerView.setVisibility(View.GONE);
        root.addView(playerView, 0, new FrameLayout.LayoutParams(-1, -1));
    }

    Bridge bridge() { return new Bridge(); }

    void pause() {
        main.post(new Runnable() { @Override public void run() {
            if (player != null) player.pause();
        }});
    }

    void destroy() {
        main.post(new Runnable() { @Override public void run() { release(); }});
    }

    private void open(final String url, final int session, String headersJson) {
        if (activeSession.get() != session) return;
        if (url == null || url.length() == 0) {
            emit("error", "empty playback URL", session);
            return;
        }
        release();
        playerView.setVisibility(View.VISIBLE);
        Map<String, String> requestHeaders = new HashMap<>();
        try {
            JSONObject headers = new JSONObject(headersJson == null ? "{}" : headersJson);
            Iterator<String> names = headers.keys();
            while (names.hasNext()) {
                String name = names.next();
                requestHeaders.put(name, headers.getString(name));
            }
        } catch (JSONException ignored) {
            requestHeaders.clear();
        }
        DefaultHttpDataSource.Factory dataSource = new DefaultHttpDataSource.Factory()
                .setUserAgent("Mozilla/5.0 (Linux; Android 6.0; TV) AppleWebKit/537.36 Chrome/120 Safari/537.36")
                .setAllowCrossProtocolRedirects(true);
        if (!requestHeaders.isEmpty()) dataSource.setDefaultRequestProperties(requestHeaders);
        final ExoPlayer nextPlayer = new ExoPlayer.Builder(playerView.getContext()).build();
        player = nextPlayer;
        playerView.setPlayer(nextPlayer);
        HlsMediaSource mediaSource = new HlsMediaSource.Factory(dataSource)
                .createMediaSource(MediaItem.fromUri(url));
        nextPlayer.addListener(new Player.Listener() {
            @Override public void onPlaybackStateChanged(int state) {
                if (player != nextPlayer || activeSession.get() != session) return;
                if (state == Player.STATE_BUFFERING) emit("buffering", "", session);
                else if (state == Player.STATE_ENDED) emit("ended", "", session);
            }

            @Override public void onIsPlayingChanged(boolean isPlaying) {
                if (player != nextPlayer || activeSession.get() != session) return;
                if (isPlaying) emit("playing", "", session);
                else if (nextPlayer.getPlaybackState() == Player.STATE_READY) emit("paused", "", session);
            }

            @Override public void onPlayerError(PlaybackException error) {
                if (player != nextPlayer || activeSession.get() != session) return;
                playerView.setVisibility(View.GONE);
                emit("error", error == null ? "native playback error" : error.getMessage(), session);
            }

            @Override public void onRenderedFirstFrame() {
                if (player == nextPlayer && activeSession.get() == session) emit("first-frame", "", session);
            }

            @Override public void onVideoSizeChanged(VideoSize videoSize) {
                if (player != nextPlayer || activeSession.get() != session || videoSize == null) return;
                int width = videoSize.width;
                int height = videoSize.height;
                if (width > 0 && height > 0) emit("video-size", width + "x" + height, session);
            }
        });
        emit("buffering", "", session);
        nextPlayer.setMediaSource(mediaSource);
        nextPlayer.prepare();
        nextPlayer.play();
    }

    private void toggle() {
        if (player == null) return;
        if (player.isPlaying()) player.pause();
        else player.play();
    }

    void close() {
        final int session = activeSession.incrementAndGet();
        main.post(new Runnable() { @Override public void run() {
            if (activeSession.get() == session) release();
        }});
    }

    private void close(final int session) {
        activeSession.set(session);
        main.post(new Runnable() { @Override public void run() {
            if (activeSession.get() == session) release();
        }});
    }

    private void release() {
        if (player != null) {
            playerView.setPlayer(null);
            player.release();
            player = null;
        }
        playerView.setVisibility(View.GONE);
    }

    private void emit(String event, String detail, int session) {
        if (listener != null && activeSession.get() == session) listener.onPlaybackEvent(event, detail == null ? "" : detail, session);
    }

    final class Bridge {
        @JavascriptInterface public void open(final String url, String title, final int session) {
            openWithHeaders(url, title, session, "{}");
        }
        @JavascriptInterface public void openWithHeaders(final String url, String title, final int session, final String headersJson) {
            activeSession.set(session);
            main.post(new Runnable() { @Override public void run() {
                if (activeSession.get() == session) NativePlayerController.this.open(url, session, headersJson);
            }});
        }
        @JavascriptInterface public void toggle() {
            main.post(new Runnable() { @Override public void run() { NativePlayerController.this.toggle(); }});
        }
        @JavascriptInterface public void pause() {
            main.post(new Runnable() { @Override public void run() { NativePlayerController.this.pause(); }});
        }
        @JavascriptInterface public void clearForSwitch(final int session) {
            NativePlayerController.this.close(session);
        }
        @JavascriptInterface public void close() {
            NativePlayerController.this.close();
        }
    }
}
