package app.overspan.viewer;

import java.io.Closeable;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * The phone's end of a USB link to a computer (Android Open Accessory). It
 * listens on a local port and carries every connection made to it over the
 * one USB pipe, so the rest of the app talks plain HTTP and WebSocket to
 * 127.0.0.1 as if the computer were there. The server's internal/aoa/mux.go
 * speaks the same frames: type (1 byte), stream id (4), length (2), payload.
 *
 * Plain Java on purpose: tests run it on a desktop JVM against a real server.
 */
final class UsbMux {
    static final int HELLO = 1, OPEN = 2, DATA = 3, CLOSE = 4, PING = 5;
    static final int MAX_PAYLOAD = 16000;
    static final String HELLO_TEXT = "OVERSPAN/1";
    /** The accessory driver hands over at most 16 KiB per read, and needs a buffer that large. */
    private static final int USB_BUFFER = 16384;
    private static final int PACKET_ALIGN = 64;

    interface Listener { void onChange(UsbMux m); }

    /** The open link, if any: there is one cable, so one link per process. */
    static volatile UsbMux current;

    private final InputStream in;
    private final OutputStream out;
    private final Closeable device;
    private final Listener listener;
    private final Map<Integer, Socket> streams = new ConcurrentHashMap<>();
    private final AtomicInteger nextId = new AtomicInteger(1);
    private final Object writeLock = new Object();
    private ServerSocket server;
    private volatile boolean ready, closed;

    UsbMux(InputStream in, OutputStream out, Closeable device, Listener listener) {
        this.in = in;
        this.out = out;
        this.device = device;
        this.listener = listener;
    }

    /** Opens the local port (preferred if free, else any) and says hello to the computer. */
    void start(int preferredPort) throws IOException {
        InetAddress lo = InetAddress.getByName("127.0.0.1");
        try {
            server = new ServerSocket();
            server.setReuseAddress(true);
            server.bind(new InetSocketAddress(lo, preferredPort));
        } catch (IOException e) { // taken, say by an adb tunnel on 7940
            server = new ServerSocket(0, 50, lo);
        }
        sayHello();
        thread("usb-read", this::readLoop);
        thread("usb-accept", this::acceptLoop);
        // Repeat hello until the computer answers: one sent while Overspan was
        // restarting there is lost, and the new run waits to hear from us.
        thread("usb-hello", () -> {
            while (!closed && !ready) {
                try { Thread.sleep(2000); } catch (InterruptedException e) { return; }
                if (!closed && !ready) {
                    try { sayHello(); } catch (IOException e) { close(); return; }
                }
            }
        });
    }

    private void sayHello() throws IOException {
        send(HELLO, 0, HELLO_TEXT.getBytes(StandardCharsets.US_ASCII), 0, HELLO_TEXT.length());
    }

    /** True once the computer answered hello. */
    boolean ready() { return ready && !closed; }

    boolean closed() { return closed; }

    int port() { return server == null ? -1 : server.getLocalPort(); }

    void close() {
        if (closed) return;
        closed = true;
        ready = false;
        try { if (server != null) server.close(); } catch (IOException ignored) { }
        for (Socket s : streams.values()) closeQuietly(s);
        streams.clear();
        closeQuietly(device);
        if (current == this) current = null;
        if (listener != null) listener.onChange(this);
    }

    private static void thread(String name, Runnable r) {
        Thread t = new Thread(r, name);
        t.setDaemon(true);
        t.start();
    }

    private static void closeQuietly(Closeable c) {
        try { if (c != null) c.close(); } catch (IOException ignored) { }
    }

    /**
     * Writes one frame. Every USB transfer must end with a short packet or
     * the computer waits for more, so a length that is a multiple of the
     * packet size goes out one byte short, the byte following on its own.
     */
    private void send(int type, int id, byte[] p, int off, int len) throws IOException {
        byte[] f = new byte[7 + len];
        f[0] = (byte) type;
        f[1] = (byte) (id >>> 24); f[2] = (byte) (id >>> 16); f[3] = (byte) (id >>> 8); f[4] = (byte) id;
        f[5] = (byte) (len >>> 8); f[6] = (byte) len;
        System.arraycopy(p, off, f, 7, len);
        synchronized (writeLock) {
            int done = 0;
            while (done < f.length) {
                int c = chunk(f.length - done);
                out.write(f, done, c);
                done += c;
            }
            out.flush();
        }
    }

    static int chunk(int n) {
        int c = Math.min(n, USB_BUFFER - 1);
        if (c % PACKET_ALIGN == 0) c--;
        return c;
    }

    private void sendQuietly(int type, int id) {
        try { send(type, id, new byte[0], 0, 0); } catch (IOException e) { close(); }
    }

    private void acceptLoop() {
        while (!closed) {
            Socket s;
            try { s = server.accept(); } catch (IOException e) { return; }
            if (!ready) { closeQuietly(s); continue; }
            int id = nextId.getAndIncrement();
            streams.put(id, s);
            try { send(OPEN, id, new byte[0], 0, 0); } catch (IOException e) { close(); return; }
            thread("usb-stream-" + id, () -> pump(id, s));
        }
    }

    /** Copies one local connection's bytes to the computer. */
    private void pump(int id, Socket s) {
        byte[] buf = new byte[MAX_PAYLOAD];
        try {
            InputStream sin = s.getInputStream();
            for (int n; (n = sin.read(buf)) > 0; ) send(DATA, id, buf, 0, n);
        } catch (IOException ignored) {
            // the app closed it, or the link went down
        }
        if (streams.remove(id) != null) sendQuietly(CLOSE, id);
        closeQuietly(s);
    }

    private void readLoop() {
        Reader r = new Reader(in);
        byte[] payload = new byte[MAX_PAYLOAD];
        try {
            while (!closed) {
                int type = r.read();
                int id = (r.read() << 24) | (r.read() << 16) | (r.read() << 8) | r.read();
                int len = (r.read() << 8) | r.read();
                if (len > MAX_PAYLOAD) throw new IOException("frame too long");
                r.readFully(payload, len);
                switch (type) {
                    case HELLO: {
                        String h = new String(payload, 0, len, StandardCharsets.US_ASCII);
                        if (h.equals(HELLO_TEXT + "?")) {
                            // Overspan restarted on the computer while we stayed linked: our
                            // connections died with it. Drop them and introduce ourselves again.
                            ready = false;
                            for (Integer sid : streams.keySet()) closeQuietly(streams.remove(sid));
                            sayHello();
                            break;
                        }
                        if (!HELLO_TEXT.equals(h)) throw new IOException("other protocol version");
                        ready = true;
                        if (listener != null) listener.onChange(this);
                        break;
                    }
                    case DATA: {
                        Socket s = streams.get(id);
                        if (s == null) break;
                        try {
                            s.getOutputStream().write(payload, 0, len);
                        } catch (IOException e) {
                            if (streams.remove(id) != null) sendQuietly(CLOSE, id);
                            closeQuietly(s);
                        }
                        break;
                    }
                    case CLOSE: {
                        Socket s = streams.remove(id);
                        closeQuietly(s);
                        break;
                    }
                    default: // PING and anything newer
                }
            }
        } catch (IOException e) {
            // unplugged, or the computer stopped
        }
        close();
    }

    /** Reads the USB stream with full-size reads only, as the accessory driver requires. */
    private static final class Reader {
        private final InputStream in;
        private final byte[] buf = new byte[USB_BUFFER];
        private int pos, lim;

        Reader(InputStream in) { this.in = in; }

        private void fill() throws IOException {
            while (pos >= lim) {
                int n = in.read(buf, 0, buf.length);
                if (n < 0) throw new IOException("end of stream");
                pos = 0;
                lim = n;
            }
        }

        int read() throws IOException {
            fill();
            return buf[pos++] & 0xff;
        }

        void readFully(byte[] dst, int len) throws IOException {
            int done = 0;
            while (done < len) {
                fill();
                int n = Math.min(len - done, lim - pos);
                System.arraycopy(buf, pos, dst, done, n);
                pos += n;
                done += n;
            }
        }
    }
}
