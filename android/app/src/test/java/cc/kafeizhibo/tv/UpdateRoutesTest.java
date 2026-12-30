package cc.kafeizhibo.tv;

import org.junit.Test;
import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import static org.junit.Assert.*;

public class UpdateRoutesTest {
    private static final String ORIGIN = "https://github.com/example/release";

    @Test public void routeOrderMemoryExpiryAndDirectOnly() {
        String remembered = UpdatePolicy.BUILTIN_PROXIES[2];
        List<List<String>> groups = UpdateRoutes.batches(ORIGIN, null, remembered);
        assertEquals(Arrays.asList(remembered + ORIGIN), groups.get(0));
        assertEquals(Arrays.asList(ORIGIN), groups.get(groups.size()-1));
        List<String> flat = new ArrayList<>();
        for (List<String> group : groups) { assertTrue(group.size() <= 2); flat.addAll(group); }
        assertEquals(5, flat.size());
        assertEquals(new HashSet<>(Arrays.asList(UpdatePolicy.sources(ORIGIN, null))), new HashSet<>(flat));
        long now = 123456789L;
        assertEquals(remembered, UpdateRoutes.recent(remembered, now-1, now, null));
        assertEquals("", UpdateRoutes.recent(remembered, now+1, now, null));
        assertEquals("", UpdateRoutes.recent(remembered, now-UpdateRoutes.ROUTE_MEMORY_MS, now, null));
        assertEquals("", UpdateRoutes.recent("https://invalid.test/", now-1, now, null));
        assertEquals("", UpdateRoutes.recent(remembered, now-1, now, ""));
        assertEquals("", UpdateRoutes.prefix(ORIGIN, ORIGIN));
        assertEquals(Arrays.asList(Arrays.asList(ORIGIN)), UpdateRoutes.batches(ORIGIN, "", remembered));
    }

    @Test public void coldStartAndExplicitPreference() {
        List<List<String>> groups = UpdateRoutes.batches(ORIGIN, null, "");
        assertEquals(3, groups.size());
        assertEquals(2, groups.get(0).size()); assertEquals(2, groups.get(1).size());
        String selected = UpdatePolicy.BUILTIN_PROXIES[3];
        assertEquals(Arrays.asList(selected+ORIGIN), UpdateRoutes.batches(ORIGIN,selected,UpdatePolicy.BUILTIN_PROXIES[1]).get(0));
    }

    @Test public void probeRequiresActualBoundedZipBody() throws Exception {
        byte[] body = new byte[UpdateRoutes.PROBE_BYTES*2];
        body[0]='P';body[1]='K';body[2]=3;body[3]=4;
        ByteArrayInputStream input = new ByteArrayInputStream(body);
        UpdateRoutes.requireApkPrefix(input, body.length);
        assertEquals(UpdateRoutes.PROBE_BYTES,input.available());
        for(byte[] invalid : new byte[][]{new byte[0], Arrays.copyOf(body,4), new byte[UpdateRoutes.PROBE_BYTES]}){
            try{UpdateRoutes.requireApkPrefix(new ByteArrayInputStream(invalid),body.length);fail("bad probe");}
            catch(IOException expected){}
        }
    }

    @Test public void lowSpeedWindowRejectsTrickleOnlyAfterFullWindow() throws Exception {
        UpdateRoutes.SpeedWindow speed = new UpdateRoutes.SpeedWindow();
        speed.received(1,100);speed.received(5,10099);
        try{speed.received(6,10100);fail("trickle accepted");}catch(IOException expected){}
        UpdateRoutes.SpeedWindow normal = new UpdateRoutes.SpeedWindow();
        normal.received(1,100);normal.received(20*1024*10+1,10100);
    }

    @Test public void pairedProbeCancelsLoserAndNeverUsesMoreThanTwoWorkers() throws Exception {
        UpdateTransport transport = new UpdateTransport("fixture");
        CountDownLatch started = new CountDownLatch(2), loserEnded = new CountDownLatch(1);
        AtomicInteger active = new AtomicInteger(), max = new AtomicInteger();
        try {
            List<UpdateTransport.Result<String>> result = transport.batch(Arrays.asList("slow","good"), ()->{}, 1000, true, attempt -> {
                int current = active.incrementAndGet();max.updateAndGet(n->Math.max(n,current));started.countDown();
                try {
                    assertTrue(started.await(1,TimeUnit.SECONDS));
                    if("slow".equals(attempt.source)){
                        try{Thread.sleep(5000);throw new IOException("expected cancellation");}
                        finally{loserEnded.countDown();}
                    }
                    return "verified";
                } finally {active.decrementAndGet();}
            });
            assertEquals(1,result.size());assertEquals("good",result.get(0).source);
            assertEquals(2,max.get());assertTrue(loserEnded.await(1,TimeUnit.SECONDS));
        } finally {transport.shutdown();}
    }

    @Test public void failedBodiesAreSkippedAndDirectIsLast() throws Exception {
        UpdateTransport transport = new UpdateTransport("fixture");
        try {
            for(boolean allFail : new boolean[]{false,true}){
                List<String> seen = java.util.Collections.synchronizedList(new ArrayList<>());
                String winner=null;
                for(List<String> group : UpdateRoutes.batches(ORIGIN,null,"")){
                    List<UpdateTransport.Result<String>> results=transport.batch(group,()->{},1000,true,attempt->{
                        seen.add(attempt.source);
                        if(!attempt.source.equals(ORIGIN)&&(allFail||!attempt.source.equals(UpdatePolicy.BUILTIN_PROXIES[2]+ORIGIN)))throw new IOException("bad body");
                        return "verified";
                    });
                    if(!results.isEmpty()){winner=results.get(0).source;break;}
                }
                assertEquals(allFail?ORIGIN:UpdatePolicy.BUILTIN_PROXIES[2]+ORIGIN,winner);
                assertEquals(allFail,seen.contains(ORIGIN));
                if(allFail)assertEquals(5,seen.size());
            }
        } finally {transport.shutdown();}
    }
}
