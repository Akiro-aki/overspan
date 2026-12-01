package app.overspan.viewer;

import java.net.HttpURLConnection;
import java.net.Socket;
import java.net.URL;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;

/**
 * Runs the app's real UsbMux, Discovery and WsClient through the server's
 * real USB link code. A TCP connection stands in for the USB cable: the
 * server treats it as a phone in accessory mode (OVERSPAN_USB_TEST_LISTEN).
 *
 *   java UsbCheck <adminKey> <serverPort> <linkPort>      (tests/usb-link.sh runs it)
 */
public final class UsbCheck {
    static int fails = 0;
    static void ok(boolean c, String m) { System.out.println((c ? "PASS  " : "FAIL  ") + m); if (!c) fails++; }
    static String key;
    static int serverPort;

    public static void main(String[] a) throws Exception {
        key = a[0];
        serverPort = Integer.parseInt(a[1]);
        int linkPort = Integer.parseInt(a[2]);

        boolean shortEnds = true;
        for (int n = 1; n < 70000; n++) { int c = UsbMux.chunk(n); if (c < 1 || c > n || c >= 16384 || c % 64 == 0) shortEnds = false; }
        ok(shortEnds, "every USB write ends with a short packet and fits the accessory buffer");

        // "plug in": the cable, then the app's link on it
        Socket cable = new Socket("127.0.0.1", linkPort);
        CountDownLatch up = new CountDownLatch(1), down = new CountDownLatch(1);
        UsbMux mux = new UsbMux(cable.getInputStream(), cable.getOutputStream(), cable, m -> {
            if (m.ready()) up.countDown();
            if (m.closed()) down.countDown();
        });
        UsbMux.current = mux;
        mux.start(0);
        ok(up.await(3, TimeUnit.SECONDS), "link: the computer answered hello");
        int port = mux.port();
        ok(waitFor(() -> http("GET", "/api/state").contains("\"model\":\"Test link\",\"via\":\"app\",\"state\":\"ready\""), 3000),
                "dashboard lists the link as ready");

        // discovery finds the computer through the link
        CountDownLatch found = new CountDownLatch(1);
        AtomicReference<Computer> hit = new AtomicReference<>();
        Discovery d = new Discovery();
        d.start(c -> { if (c.usb) { hit.set(c); found.countDown(); } });
        ok(found.await(6, TimeUnit.SECONDS) && hit.get().port == port && Computer.isUsbHost(hit.get().host),
                "discovery finds the computer on the cable: " + (hit.get() == null ? "-" : hit.get().title() + " " + hit.get().key()));
        d.stop();

        // the dashboard must not be reachable through the cable
        HttpURLConnection h = (HttpURLConnection) new URL("http://127.0.0.1:" + port + "/admin").openConnection();
        ok(h.getResponseCode() == 404, "the dashboard is not served over the cable (" + h.getResponseCode() + ")");
        h.disconnect();

        // a viewer session through the link: approval, then frames
        WsClient ws = new WsClient();
        CountDownLatch ready = new CountDownLatch(1), frame = new CountDownLatch(1), waiting = new CountDownLatch(1), asleep = new CountDownLatch(1), closed = new CountDownLatch(1);
        StringBuilder log = new StringBuilder();
        ws.connect("127.0.0.1", port, "Overspan-Android/0.2.1 (Android 15; JVM test)", new WsClient.Listener() {
            public void onOpen() {
                ws.send("{\"t\":\"hello\",\"device\":\"jvmusb0123456789\",\"name\":\"USB check\",\"mode\":\"mirror\",\"width\":1280,\"height\":800,\"scale\":1}");
            }
            public void onText(String t) {
                log.append(t).append('\n');
                if (t.contains("\"t\":\"wait\"")) waiting.countDown();
                if (t.contains("\"t\":\"ready\"")) ready.countDown();
                if (t.contains("\"code\":\"asleep\"")) asleep.countDown();
            }
            public void onBinary(byte[] b) {
                long seq = (b[2] & 0xff) | (b[3] & 0xff) << 8 | (b[4] & 0xff) << 16 | (long) (b[5] & 0xff) << 24;
                ws.send("{\"t\":\"ack\",\"sq\":" + seq + "}");
                frame.countDown();
            }
            public void onClosed(String r) { log.append("closed: ").append(r).append('\n'); closed.countDown(); }
        });
        ok(waiting.await(5, TimeUnit.SECONDS), "viewer over the cable: asked to wait for approval");
        String state = http("GET", "/api/state");
        java.util.regex.Matcher m = java.util.regex.Pattern.compile("\"id\":\"([0-9a-f]+)\",\"deviceId\":\"jvmusb0123456789\"[^}]*\"link\":\"usb\"").matcher(state);
        ok(m.find(), "dashboard shows the viewer as connected by USB");
        if (m.find(0)) http("POST", "/api/viewers/" + m.group(1) + "/approve");
        ok(ready.await(20, TimeUnit.SECONDS), "approved: ready");
        boolean gotFrame = frame.await(7, TimeUnit.SECONDS);
        if (gotFrame) ok(true, "frames arrive over the cable and are acked");
        else ok(asleep.getCount() == 0, "no frames, and the server explained the screen is asleep");

        // "unplug"
        cable.close();
        ok(down.await(3, TimeUnit.SECONDS) && mux.closed(), "unplugging closes the link");
        ok(closed.await(5, TimeUnit.SECONDS), "the viewer session sees the cable go");
        boolean portClosed;
        try (Socket s = new Socket("127.0.0.1", port)) { portClosed = false; } catch (Exception e) { portClosed = true; }
        ok(portClosed, "the local port closes with the link");
        ok(waitFor(() -> !http("GET", "/api/state").contains("jvmusb0123456789"), 5000), "the server drops the viewer");
        ok(UsbMux.current == null, "no link is left as current");

        if (fails > 0) System.out.println(log);
        System.out.println(fails == 0 ? "\nall checks passed" : "\n" + fails + " failed");
        System.exit(fails == 0 ? 0 : 1);
    }

    interface Cond { boolean test() throws Exception; }

    static boolean waitFor(Cond c, long ms) throws Exception {
        long end = System.currentTimeMillis() + ms;
        do { if (c.test()) return true; Thread.sleep(200); } while (System.currentTimeMillis() < end);
        return false;
    }

    static String http(String method, String path) throws Exception {
        HttpURLConnection h = (HttpURLConnection) new URL("http://localhost:" + serverPort + path).openConnection();
        h.setRequestMethod(method);
        h.setRequestProperty("X-Overspan-Key", key);
        if (method.equals("POST")) { h.setDoOutput(true); h.getOutputStream().close(); }
        return new String(h.getInputStream().readAllBytes());
    }
}
