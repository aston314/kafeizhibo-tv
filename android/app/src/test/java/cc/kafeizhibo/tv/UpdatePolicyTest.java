package cc.kafeizhibo.tv;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import org.junit.Test;

public final class UpdatePolicyTest {
    @Test public void automaticProxyOrderAndDirectAreCompatibleWithLegacyChoice() {
        String origin = "https://github.com/example/app/update.json";
        assertArrayEquals(new String[]{"https://gh-proxy.com/" + origin, "https://v4.gh-proxy.org/" + origin,
                "https://gh-proxy.org/" + origin, "https://ghfast.top/" + origin, origin}, UpdatePolicy.sources(origin, null));
        assertArrayEquals(new String[]{"https://ghfast.top/" + origin, "https://gh-proxy.com/" + origin,
                "https://v4.gh-proxy.org/" + origin, "https://gh-proxy.org/" + origin, origin},
                UpdatePolicy.sources(origin, UpdatePolicy.legacyPreferredProxy("a,b,c")));
        assertArrayEquals(new String[]{origin}, UpdatePolicy.sources(origin, ""));
        assertArrayEquals(new String[]{origin}, UpdatePolicy.sources(origin, UpdatePolicy.legacyPreferredProxy("direct")));
        assertTrue(UpdatePolicy.legacyPreferredProxy("a,a,c") == null);
        assertTrue(UpdatePolicy.legacyPreferredProxy(null) == null);
    }

    @Test public void validKnownCatalogCannotBeClearedByStaleMirrorAndAttemptsExpireHourly() {
        assertTrue(UpdatePolicy.automaticCheckDue(3600001L, 1L));
        assertFalse(UpdatePolicy.automaticCheckDue(3600000L, 1L));
        assertTrue(UpdatePolicy.automaticCheckDue(2L, 3L));
        assertFalse(UpdatePolicy.acceptsCatalog(9, 8, 10, 0, false));
        assertTrue(UpdatePolicy.acceptsCatalog(9, 8, 10, 0, true));
        assertFalse(UpdatePolicy.acceptsCatalog(7, 8, 10, 0, true));
        int fence = UpdatePolicy.nextRollbackFence(0, 10, 9, true);
        assertFalse(UpdatePolicy.acceptsCatalog(10, 8, 9, fence, false));
        assertTrue(UpdatePolicy.acceptsCatalog(11, 8, 9, fence, false));
        assertTrue(UpdatePolicy.compatibleUpdate(9, 23, 8, 23));
        assertFalse(UpdatePolicy.compatibleUpdate(9, 26, 8, 23));
    }

    @Test public void validatesUpdateManifestIdentityAndReleasePath() {
        String sha256 = String.format(java.util.Locale.ROOT, "%064d", 0).replace('0', 'a');
        UpdatePolicy.validateManifest("cc.kafeizhibo.tv", 10, "0.1.9", 23, 1024, sha256,
                "https://github.com/aston314/kafeizhibo-tv/releases/download/v0.1.9/sports-live-tv-0.1.9.apk",
                "cc.kafeizhibo.tv", 9, "0.1.8");
        assertInvalidManifest("https://example.com/evil.apk", sha256);
        assertInvalidManifest("http://github.com/aston314/kafeizhibo-tv/releases/download/v0.1.9/sports-live-tv-0.1.9.apk", sha256);
    }

    @Test public void requiresExactPackageVersionAndSignerSet() {
        assertTrue(UpdatePolicy.matchingArchive("cc.kafeizhibo.tv", 9, "cc.kafeizhibo.tv", 10,
                "0.1.9", 10, "0.1.9", new String[]{"a", "b"}, new String[]{"b", "a"}));
        assertFalse(UpdatePolicy.matchingArchive("cc.kafeizhibo.tv", 9, "cc.other.tv", 10,
                "0.1.9", 10, "0.1.9", new String[]{"a"}, new String[]{"a"}));
        assertFalse(UpdatePolicy.matchingArchive("cc.kafeizhibo.tv", 9, "cc.kafeizhibo.tv", 10,
                "0.1.9", 10, "0.1.9", new String[]{"a"}, new String[]{"b"}));
    }

    private void assertInvalidManifest(String download, String sha256) {
        try {
            UpdatePolicy.validateManifest("cc.kafeizhibo.tv", 10, "0.1.9", 23, 1024, sha256,
                    download, "cc.kafeizhibo.tv", 9, "0.1.8");
            fail("expected invalid download URL");
        } catch (IllegalArgumentException expected) {
            assertTrue(expected.getMessage().contains("地址"));
        }
    }
}
