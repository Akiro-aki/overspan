package app.overspan.viewer;

import android.Manifest;
import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.ImageFormat;
import android.graphics.Matrix;
import android.graphics.Rect;
import android.graphics.RectF;
import android.graphics.SurfaceTexture;
import android.graphics.YuvImage;
import android.hardware.camera2.CameraAccessException;
import android.hardware.camera2.CameraCaptureSession;
import android.hardware.camera2.CameraCharacteristics;
import android.hardware.camera2.CameraDevice;
import android.hardware.camera2.CameraManager;
import android.hardware.camera2.CaptureRequest;
import android.hardware.camera2.params.StreamConfigurationMap;
import android.hardware.display.DisplayManager;
import android.media.Image;
import android.media.ImageReader;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.Looper;
import android.os.SystemClock;
import android.provider.Settings;
import android.util.Range;
import android.util.Size;
import android.view.Display;
import android.view.LayoutInflater;
import android.view.Surface;
import android.view.TextureView;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.InputMethodManager;
import android.widget.Button;
import android.widget.EditText;
import android.widget.RadioGroup;
import android.widget.SeekBar;
import android.widget.Switch;
import android.widget.TextView;

import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.nio.ByteBuffer;
import java.util.Arrays;
import java.util.HashSet;
import java.util.Set;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * C05: this device's camera as the computer's webcam. Camera2 hands YUV frames
 * to an encoder thread, which compresses them to JPEG and sends each one with
 * a 4-byte header ('O','C', clockwise quarter turns, flags) over the same
 * link as the display. The computer acknowledges every picture; at most two
 * are in flight, and frames that arrive while none may be sent are dropped.
 */
public final class CameraActivity extends Activity {
    private static final int REQ_CAMERA = 1;
    private static final int MAX_IN_FLIGHT = 2;

    private final Handler ui = new Handler(Looper.getMainLooper());
    private Prefs prefs;
    private TextureView preview;
    private View status, pinBox, spinner, toolbar, torchBtn, switchBtn;
    private TextView statusTitle, statusText, pinError, banner, stats, dim;
    private EditText pin;
    private Button retryBtn;

    // connection
    private String host, name;
    private int port;
    private WsClient ws;
    private volatile boolean live;
    private boolean userClosed, started;
    private String pinValue = "";
    private JSONObject lastError;
    private int retries;
    private String serverName = "";
    private final AtomicInteger credits = new AtomicInteger();
    private final AtomicInteger sentFrames = new AtomicInteger();

    // camera (touched on the UI thread, except the volatile fields the encoder reads)
    private CameraManager manager;
    private HandlerThread camThread, encThread;
    private Handler camHandler, encHandler;
    private String camId;
    private volatile int sensorDeg;
    private volatile boolean front;
    private volatile int rotation; // Surface.ROTATION_*
    private boolean hasFlash, afVideo, torch;
    private Size size;
    private Range<Integer> fpsRange;
    private CameraDevice cam;
    private CameraCaptureSession session;
    private ImageReader reader;
    private Surface previewSurface;
    private boolean sessionStarting;
    private int camGen;
    private DisplayManager displays;

    // encoder thread only
    private byte[] nv21, rowU, rowV;
    private final ByteArrayOutputStream jpeg = new ByteArrayOutputStream(1 << 17);
    private long lastSent;

    // ------------------------------------------------------------ lifecycle

    @Override
    protected void onCreate(Bundle b) {
        super.onCreate(b);
        setContentView(R.layout.activity_camera);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        prefs = new Prefs(this);
        host = getIntent().getStringExtra("host");
        port = getIntent().getIntExtra("port", 7940);
        name = getIntent().getStringExtra("name");
        manager = (CameraManager) getSystemService(CAMERA_SERVICE);

        preview = findViewById(R.id.preview);
        status = findViewById(R.id.status);
        toolbar = findViewById(R.id.toolbar);
        pinBox = findViewById(R.id.pin_box);
        spinner = findViewById(R.id.status_spin);
        statusTitle = findViewById(R.id.status_title);
        statusText = findViewById(R.id.status_text);
        pinError = findViewById(R.id.pin_error);
        pin = findViewById(R.id.pin);
        banner = findViewById(R.id.banner);
        stats = findViewById(R.id.stats);
        dim = findViewById(R.id.dim);
        torchBtn = findViewById(R.id.tb_torch);
        switchBtn = findViewById(R.id.tb_switch);
        retryBtn = findViewById(R.id.btn_retry);

        switchBtn.setOnClickListener(v -> switchCamera());
        torchBtn.setOnClickListener(v -> { torch = !torch; torchBtn.setActivated(torch); repeat(); });
        findViewById(R.id.tb_dim).setOnClickListener(v -> setDim(true));
        dim.setOnClickListener(v -> setDim(false));
        findViewById(R.id.tb_settings).setOnClickListener(v -> openSettings());
        findViewById(R.id.tb_disconnect).setOnClickListener(v -> confirmDisconnect());
        findViewById(R.id.btn_back).setOnClickListener(v -> { userClosed = true; finish(); });
        findViewById(R.id.pin_go).setOnClickListener(v -> submitPin());
        pin.setOnEditorActionListener((v, id, e) -> { if (id == EditorInfo.IME_ACTION_DONE) { submitPin(); return true; } return false; });
        preview.setSurfaceTextureListener(textureListener);

        camThread = new HandlerThread("camera");
        camThread.start();
        camHandler = new Handler(camThread.getLooper());
        encThread = new HandlerThread("camera-encode");
        encThread.start();
        encHandler = new Handler(encThread.getLooper());

        displays = (DisplayManager) getSystemService(DISPLAY_SERVICE);
        displays.registerDisplayListener(displayListener, ui);
        rotation = displayRotation();
        immersive();
        ui.postDelayed(statsTick, 1000);
    }

    @Override
    protected void onStart() {
        super.onStart();
        start();
    }

    @Override
    protected void onStop() {
        super.onStop();
        // The camera is only ours while the screen is: let it go, and come back with it.
        stop();
    }

    @Override
    protected void onDestroy() {
        super.onDestroy();
        userClosed = true;
        ui.removeCallbacksAndMessages(null);
        stop();
        displays.unregisterDisplayListener(displayListener);
        camThread.quitSafely();
        encThread.quitSafely();
    }

    @Override
    public void onWindowFocusChanged(boolean hasFocus) {
        super.onWindowFocusChanged(hasFocus);
        if (hasFocus) immersive();
    }

    @SuppressWarnings("deprecation")
    private void immersive() {
        if (Build.VERSION.SDK_INT >= 30) {
            getWindow().setDecorFitsSystemWindows(false);
            WindowInsetsController c = getWindow().getInsetsController();
            if (c != null) {
                c.hide(WindowInsets.Type.systemBars());
                c.setSystemBarsBehavior(WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE);
            }
        } else {
            getWindow().getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY
                    | View.SYSTEM_UI_FLAG_FULLSCREEN | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION
                    | View.SYSTEM_UI_FLAG_LAYOUT_STABLE | View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN
                    | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION);
        }
    }

    private void start() {
        if (started) return;
        if (checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            showStatus(getString(R.string.cam_permission_title), getString(R.string.cam_permission_text), false, true, false, null);
            retryBtn.setText(R.string.cam_permission_allow);
            requestPermissions(new String[]{Manifest.permission.CAMERA}, REQ_CAMERA);
            return;
        }
        if (!pickCamera()) {
            showStatus(getString(R.string.st_camera), getString(R.string.cam_none), false, false, false, null);
            return;
        }
        started = true;
        retryBtn.setText(R.string.retry);
        openCamera();
        retries = 0;
        connect();
    }

    private void stop() {
        if (!started) return;
        started = false;
        userClosed = true;
        live = false;
        if (ws != null) { ws.send("{\"t\":\"bye\"}"); ws.close(); ws = null; }
        closeCamera();
        setDim(false);
    }

    @Override
    public void onRequestPermissionsResult(int req, String[] perms, int[] results) {
        if (req != REQ_CAMERA) return;
        if (results.length > 0 && results[0] == PackageManager.PERMISSION_GRANTED) start();
        // otherwise the status screen offers "Allow camera" again
    }

    private void askAgain() {
        if (checkSelfPermission(Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) { start(); return; }
        if (shouldShowRequestPermissionRationale(Manifest.permission.CAMERA)) {
            requestPermissions(new String[]{Manifest.permission.CAMERA}, REQ_CAMERA);
        } else {
            // asked before and "don't ask again": only the app's settings page can allow it now
            startActivity(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", getPackageName(), null)));
        }
    }

    // ------------------------------------------------------------- camera

    /** Picks the camera, picture size and frame rate. Needs no camera access yet. */
    private boolean pickCamera() {
        try {
            String fallback = null, chosen = null;
            for (String id : manager.getCameraIdList()) {
                CameraCharacteristics ch = manager.getCameraCharacteristics(id);
                Integer facing = ch.get(CameraCharacteristics.LENS_FACING);
                boolean isFront = facing != null && facing == CameraCharacteristics.LENS_FACING_FRONT;
                if (ch.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP) == null) continue;
                if (fallback == null) fallback = id;
                if (isFront == prefs.camFront() && chosen == null) chosen = id;
            }
            if (chosen == null) chosen = fallback;
            if (chosen == null) return false;
            CameraCharacteristics ch = manager.getCameraCharacteristics(chosen);
            camId = chosen;
            Integer facing = ch.get(CameraCharacteristics.LENS_FACING);
            front = facing != null && facing == CameraCharacteristics.LENS_FACING_FRONT;
            Integer so = ch.get(CameraCharacteristics.SENSOR_ORIENTATION);
            sensorDeg = so == null ? 0 : so;
            Boolean flash = ch.get(CameraCharacteristics.FLASH_INFO_AVAILABLE);
            hasFlash = flash != null && flash;
            if (!hasFlash) torch = false;
            int[] af = ch.get(CameraCharacteristics.CONTROL_AF_AVAILABLE_MODES);
            afVideo = false;
            if (af != null) for (int m : af) afVideo |= m == CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_VIDEO;
            StreamConfigurationMap map = ch.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP);
            size = chooseSize(map.getOutputSizes(ImageFormat.YUV_420_888), map.getOutputSizes(SurfaceTexture.class), prefs.camRes());
            fpsRange = chooseFps(ch.get(CameraCharacteristics.CONTROL_AE_AVAILABLE_TARGET_FPS_RANGES), prefs.camFps());
            boolean two = manager.getCameraIdList().length > 1;
            switchBtn.setVisibility(two ? View.VISIBLE : View.GONE);
            torchBtn.setVisibility(hasFlash ? View.VISIBLE : View.GONE);
            torchBtn.setActivated(torch);
            return size != null;
        } catch (CameraAccessException | RuntimeException e) {
            return false;
        }
    }

    /** The largest 16:9 size up to the asked number of lines, else the closest fit. */
    static Size chooseSize(Size[] yuv, Size[] tex, int lines) {
        if (yuv == null || yuv.length == 0) return null;
        Set<String> ok = new HashSet<>();
        if (tex != null) for (Size s : tex) ok.add(s.toString());
        Size wide = null, any = null, smallest = null;
        for (Size s : yuv) {
            if (!ok.isEmpty() && !ok.contains(s.toString())) continue;
            int w = Math.max(s.getWidth(), s.getHeight()), h = Math.min(s.getWidth(), s.getHeight());
            long area = (long) w * h;
            if (smallest == null || area < (long) smallest.getWidth() * smallest.getHeight()) smallest = s;
            if (h > lines) continue;
            if (Math.abs(w * 9 - h * 16) <= w / 50 && (wide == null || area > (long) wide.getWidth() * wide.getHeight())) wide = s;
            if (any == null || area > (long) any.getWidth() * any.getHeight()) any = s;
        }
        return wide != null ? wide : any != null ? any : smallest;
    }

    /** The steadiest range that reaches the asked rate without going over it. */
    static Range<Integer> chooseFps(Range<Integer>[] ranges, int fps) {
        if (ranges == null) return null;
        Range<Integer> best = null;
        for (Range<Integer> r : ranges) {
            if (r.getUpper() > fps) continue;
            if (best == null || r.getUpper() > best.getUpper()
                    || (r.getUpper().equals(best.getUpper()) && r.getLower() > best.getLower())) best = r;
        }
        if (best != null) return best;
        for (Range<Integer> r : ranges) if (best == null || r.getUpper() < best.getUpper()) best = r;
        return best;
    }

    /** Clockwise turn that makes the camera's picture upright as this device is held. */
    private int turn() {
        int deg = rotation * 90;
        return front ? (sensorDeg + deg) % 360 : (sensorDeg - deg + 360) % 360;
    }

    @SuppressLint("MissingPermission")
    private void openCamera() {
        if (cam != null || camId == null) return;
        final int gen = ++camGen;
        reader = ImageReader.newInstance(size.getWidth(), size.getHeight(), ImageFormat.YUV_420_888, 3);
        reader.setOnImageAvailableListener(this::onImage, encHandler);
        try {
            manager.openCamera(camId, new CameraDevice.StateCallback() {
                @Override public void onOpened(CameraDevice d) {
                    ui.post(() -> {
                        if (gen != camGen) { d.close(); return; }
                        cam = d;
                        startSession();
                    });
                }
                @Override public void onDisconnected(CameraDevice d) {
                    d.close();
                    ui.post(() -> { if (gen == camGen) cameraFailed(); });
                }
                @Override public void onError(CameraDevice d, int error) {
                    d.close();
                    ui.post(() -> { if (gen == camGen) cameraFailed(); });
                }
            }, camHandler);
        } catch (CameraAccessException | RuntimeException e) {
            cameraFailed();
        }
    }

    @SuppressWarnings("deprecation")
    private void startSession() {
        if (cam == null || session != null || sessionStarting || !preview.isAvailable() || reader == null) return;
        SurfaceTexture st = preview.getSurfaceTexture();
        st.setDefaultBufferSize(size.getWidth(), size.getHeight());
        previewSurface = new Surface(st);
        final CameraDevice d = cam;
        sessionStarting = true;
        configureTransform();
        try {
            d.createCaptureSession(Arrays.asList(previewSurface, reader.getSurface()), new CameraCaptureSession.StateCallback() {
                @Override public void onConfigured(CameraCaptureSession s) {
                    ui.post(() -> {
                        sessionStarting = false;
                        if (cam != d) { s.close(); return; }
                        session = s;
                        repeat();
                    });
                }
                @Override public void onConfigureFailed(CameraCaptureSession s) {
                    ui.post(() -> { sessionStarting = false; if (cam == d) cameraFailed(); });
                }
            }, camHandler);
        } catch (CameraAccessException | RuntimeException e) {
            sessionStarting = false;
            cameraFailed();
        }
    }

    private void repeat() {
        if (session == null || cam == null) return;
        try {
            CaptureRequest.Builder b = cam.createCaptureRequest(CameraDevice.TEMPLATE_RECORD);
            b.addTarget(previewSurface);
            b.addTarget(reader.getSurface());
            if (fpsRange != null) b.set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, fpsRange);
            if (afVideo) b.set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_VIDEO);
            b.set(CaptureRequest.FLASH_MODE, torch && hasFlash ? CaptureRequest.FLASH_MODE_TORCH : CaptureRequest.FLASH_MODE_OFF);
            session.setRepeatingRequest(b.build(), null, camHandler);
        } catch (CameraAccessException | RuntimeException e) {
            cameraFailed();
        }
    }

    private void closeCamera() {
        camGen++;
        sessionStarting = false;
        if (session != null) { try { session.close(); } catch (RuntimeException ignored) { } session = null; }
        if (cam != null) { cam.close(); cam = null; }
        if (reader != null) { final ImageReader r = reader; reader = null; encHandler.post(r::close); }
        if (previewSurface != null) { previewSurface.release(); previewSurface = null; }
    }

    private void cameraFailed() {
        closeCamera();
        if (isFinishing()) return;
        banner.setText(R.string.cam_error);
        banner.setVisibility(View.VISIBLE);
    }

    private void switchCamera() {
        prefs.setCamFront(!front);
        closeCamera();
        torch = false;
        if (pickCamera()) openCamera();
    }

    private final TextureView.SurfaceTextureListener textureListener = new TextureView.SurfaceTextureListener() {
        @Override public void onSurfaceTextureAvailable(SurfaceTexture s, int w, int h) { startSession(); }
        @Override public void onSurfaceTextureSizeChanged(SurfaceTexture s, int w, int h) { configureTransform(); }
        @Override public boolean onSurfaceTextureDestroyed(SurfaceTexture s) { return true; }
        @Override public void onSurfaceTextureUpdated(SurfaceTexture s) { }
    };

    private final DisplayManager.DisplayListener displayListener = new DisplayManager.DisplayListener() {
        @Override public void onDisplayAdded(int id) { }
        @Override public void onDisplayRemoved(int id) { }
        @Override public void onDisplayChanged(int id) {
            int r = displayRotation();
            if (r != rotation) { rotation = r; configureTransform(); }
        }
    };

    @SuppressWarnings("deprecation")
    private int displayRotation() {
        Display d = Build.VERSION.SDK_INT >= 30 ? getDisplay() : getWindowManager().getDefaultDisplay();
        return d == null ? Surface.ROTATION_0 : d.getRotation();
    }

    /**
     * The preview arrives upright for the device's natural orientation; turn it
     * for the current rotation and fill the view without stretching it.
     */
    private void configureTransform() {
        if (size == null || !preview.isAvailable()) return;
        float vw = preview.getWidth(), vh = preview.getHeight();
        if (vw == 0 || vh == 0) return;
        boolean sideways = sensorDeg % 180 != 0;
        float bw = sideways ? size.getHeight() : size.getWidth();
        float bh = sideways ? size.getWidth() : size.getHeight();
        int rot = rotation;
        Matrix m = new Matrix();
        float cx = vw / 2, cy = vh / 2;
        if (rot == Surface.ROTATION_90 || rot == Surface.ROTATION_270) {
            RectF view = new RectF(0, 0, vw, vh);
            RectF buf = new RectF(0, 0, bw, bh);
            buf.offset(cx - buf.centerX(), cy - buf.centerY());
            m.setRectToRect(view, buf, Matrix.ScaleToFit.FILL);
            float s = Math.max(vw / bh, vh / bw);
            m.postScale(s, s, cx, cy);
            m.postRotate(90 * (rot - 2), cx, cy);
        } else {
            float s = Math.max(vw / bw, vh / bh);
            m.setScale(bw * s / vw, bh * s / vh, cx, cy);
            if (rot == Surface.ROTATION_180) m.postRotate(180, cx, cy);
        }
        preview.setTransform(m);
    }

    // ---------------------------------------------------------- encoding

    /** Encoder thread: one camera frame to one JPEG message, when one may be sent. */
    private void onImage(ImageReader r) {
        Image img;
        try { img = r.acquireLatestImage(); } catch (RuntimeException e) { return; }
        if (img == null) return;
        try {
            WsClient w = ws;
            long now = SystemClock.uptimeMillis();
            if (!live || w == null || now - lastSent < 1000 / Math.max(5, prefs.camFps()) - 4) return;
            if (credits.getAndUpdate(c -> c > 0 ? c - 1 : c) <= 0) return;
            lastSent = now;
            w.sendBinary(encode(img));
            sentFrames.incrementAndGet();
        } catch (RuntimeException ignored) {
            // the reader closed under us while switching cameras
        } finally {
            img.close();
        }
    }

    private byte[] encode(Image img) {
        int w = img.getWidth(), h = img.getHeight();
        toNV21(img, w, h);
        jpeg.reset();
        jpeg.write('O');
        jpeg.write('C');
        jpeg.write(turn() / 90);
        jpeg.write(prefs.camMirror() ? 1 : 0);
        new YuvImage(nv21, ImageFormat.NV21, w, h, null).compressToJpeg(new Rect(0, 0, w, h), prefs.camQuality(), jpeg);
        return jpeg.toByteArray();
    }

    /** YUV_420_888 (any strides) to NV21, the layout YuvImage compresses. */
    private void toNV21(Image img, int w, int h) {
        int n = w * h;
        if (nv21 == null || nv21.length != n + n / 2) nv21 = new byte[n + n / 2];
        Image.Plane[] p = img.getPlanes();
        ByteBuffer y = p[0].getBuffer();
        int yRow = p[0].getRowStride();
        if (yRow == w && p[0].getPixelStride() == 1) {
            y.position(0);
            y.get(nv21, 0, n);
        } else {
            for (int r = 0; r < h; r++) {
                y.position(r * yRow);
                y.get(nv21, r * w, w);
            }
        }
        ByteBuffer u = p[1].getBuffer(), v = p[2].getBuffer();
        int uRow = p[1].getRowStride(), uPix = p[1].getPixelStride();
        int vRow = p[2].getRowStride(), vPix = p[2].getPixelStride();
        if (rowU == null || rowU.length < uRow) rowU = new byte[uRow];
        if (rowV == null || rowV.length < vRow) rowV = new byte[vRow];
        int out = n;
        for (int r = 0; r < h / 2; r++) {
            u.position(r * uRow);
            u.get(rowU, 0, Math.min(uRow, u.remaining()));
            v.position(r * vRow);
            v.get(rowV, 0, Math.min(vRow, v.remaining()));
            for (int c = 0; c < w / 2; c++) {
                nv21[out++] = rowV[c * vPix];
                nv21[out++] = rowU[c * uPix];
            }
        }
    }

    // --------------------------------------------------------- connection

    private void connect() {
        userClosed = false;
        lastError = null;
        live = false;
        if (status.getVisibility() == View.VISIBLE || retries == 0) {
            showStatus(getString(R.string.st_connecting), getString(R.string.st_connecting_text, name), true, false, false, null);
        }
        if (ws != null) ws.close();
        WsClient w = new WsClient();
        ws = w;
        String ua = "Overspan-Android/0.2.1 (Android " + Build.VERSION.RELEASE + "; " + Build.MODEL + ")";
        w.connect(host, port, ua, new Link(w));
    }

    /** Listens to one connection; a replaced connection's late news is ignored. */
    private final class Link implements WsClient.Listener {
        private final WsClient w;
        Link(WsClient w) { this.w = w; }

        @Override public void onOpen() {
            int t = turn();
            boolean swap = t == 90 || t == 270;
            try {
                JSONObject h = new JSONObject()
                        .put("t", "hello").put("device", prefs.deviceId()).put("name", prefs.deviceName())
                        .put("mode", "camera")
                        .put("width", swap ? size.getHeight() : size.getWidth())
                        .put("height", swap ? size.getWidth() : size.getHeight())
                        .put("fps", prefs.camFps()).put("pin", pinValue);
                w.send(h.toString());
            } catch (Exception ignored) { }
        }

        @Override public void onText(String text) {
            if (text.equals("{\"t\":\"ack\"}")) {
                credits.getAndUpdate(c -> Math.min(MAX_IN_FLIGHT, c + 1));
                return;
            }
            final JSONObject m;
            try { m = new JSONObject(text); } catch (Exception e) { return; }
            ui.post(() -> { if (w == ws) handle(m); });
        }

        @Override public void onBinary(byte[] data) { }

        @Override public void onClosed(String reason) {
            ui.post(() -> { if (w == ws) closedUi(); });
        }
    }

    private void handle(JSONObject m) {
        switch (m.optString("t")) {
            case "wait":
                showStatus(getString(R.string.st_waiting), m.optString("text"), true, false, false, null);
                break;
            case "setup":
                if (!live) showStatus(getString(R.string.st_setup_camera), "", true, false, false, null);
                break;
            case "error":
                lastError = m;
                break;
            case "ready":
                if (!"camera".equals(m.optString("mode"))) {
                    // an Overspan from before webcam mode started a screen instead
                    userClosed = true;
                    ws.send("{\"t\":\"bye\"}");
                    ws.close();
                    showStatus(getString(R.string.st_protocol), getString(R.string.cam_old_server), false, false, false, null);
                    break;
                }
                serverName = m.optString("server", name);
                retries = 0;
                credits.set(MAX_IN_FLIGHT);
                live = true;
                status.setVisibility(View.GONE);
                toolbar.setVisibility(View.VISIBLE);
                banner.setVisibility(View.GONE);
                if (cam == null && started) openCamera();
                break;
        }
    }

    private void closedUi() {
        boolean wasLive = live;
        live = false;
        if (userClosed) return;
        JSONObject e = lastError;
        lastError = null;
        if (e != null && wasLive && "shutdown".equals(e.optString("code"))) e = null; // the computer restarts: keep trying
        if (e != null) {
            String code = e.optString("code");
            if (code.equals("pin") || code.equals("pin-wrong")) {
                showStatus(getString(R.string.st_pin), getString(R.string.st_pin_text), false, false, true,
                        code.equals("pin-wrong") ? getString(R.string.st_pin_wrong) : null);
                return;
            }
            int title;
            switch (code) {
                case "denied": title = R.string.st_denied; break;
                case "disabled": title = R.string.st_disabled; break;
                case "timeout": title = R.string.st_timeout; break;
                case "camera": title = R.string.st_camera; break;
                case "protocol": title = R.string.st_protocol; break;
                default: title = R.string.st_closed;
            }
            showStatus(getString(title), e.optString("text"), false, true, false, null);
            return;
        }
        boolean cableUp = Computer.isUsbHost(host) && UsbAccess.linked();
        if (wasLive && (retries < 6 || cableUp)) {
            retries++;
            banner.setText(R.string.st_reconnecting);
            banner.setVisibility(View.VISIBLE);
            ui.postDelayed(() -> { if (started && !live) connect(); }, Math.min(4000, 600L * retries));
            return;
        }
        showStatus(getString(R.string.st_lost), getString(Computer.isUsbHost(host) ? R.string.st_lost_text_usb : R.string.st_lost_text),
                false, true, false, null);
    }

    private void showStatus(String title, String text, boolean spin, boolean retry, boolean askPin, String pinErr) {
        status.setVisibility(View.VISIBLE);
        toolbar.setVisibility(View.GONE);
        statusTitle.setText(title);
        statusText.setText(text);
        statusText.setVisibility(text == null || text.isEmpty() ? View.GONE : View.VISIBLE);
        spinner.setVisibility(spin ? View.VISIBLE : View.GONE);
        retryBtn.setVisibility(retry ? View.VISIBLE : View.GONE);
        retryBtn.setOnClickListener(v -> {
            if (checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) { askAgain(); return; }
            if (!started) { start(); return; }
            retries = 0;
            if (cam == null) openCamera();
            connect();
        });
        pinBox.setVisibility(askPin ? View.VISIBLE : View.GONE);
        pinError.setText(pinErr == null ? "" : pinErr);
        if (askPin) {
            pin.setText("");
            pin.requestFocus();
            ui.postDelayed(() -> ((InputMethodManager) getSystemService(INPUT_METHOD_SERVICE)).showSoftInput(pin, 0), 200);
        } else if (retry) {
            retryBtn.requestFocus();
        }
    }

    private void submitPin() {
        pinValue = pin.getText().toString().trim();
        ((InputMethodManager) getSystemService(INPUT_METHOD_SERVICE)).hideSoftInputFromWindow(pin.getWindowToken(), 0);
        connect();
    }

    private void disconnect() {
        stop();
        finish();
    }

    private void confirmDisconnect() {
        new AlertDialog.Builder(this)
                .setMessage(getString(R.string.disconnect_confirm, name))
                .setPositiveButton(R.string.tb_disconnect, (d, w) -> disconnect())
                .setNegativeButton(R.string.cancel, null)
                .setOnDismissListener(d -> immersive())
                .show();
    }

    @Override
    @SuppressWarnings("deprecation")
    public void onBackPressed() {
        if (dim.getVisibility() == View.VISIBLE) { setDim(false); return; }
        if (status.getVisibility() == View.VISIBLE) { userClosed = true; super.onBackPressed(); return; }
        confirmDisconnect();
    }

    // --------------------------------------------------------- dim screen

    private void setDim(boolean on) {
        dim.setVisibility(on ? View.VISIBLE : View.GONE);
        WindowManager.LayoutParams lp = getWindow().getAttributes();
        lp.screenBrightness = on ? 0.01f : WindowManager.LayoutParams.BRIGHTNESS_OVERRIDE_NONE;
        getWindow().setAttributes(lp);
        if (on) dim.requestFocus();
    }

    // ----------------------------------------------------------- settings

    private void openSettings() {
        View v = LayoutInflater.from(this).inflate(R.layout.dialog_camera_settings, null);
        RadioGroup res = v.findViewById(R.id.k_res);
        res.check(prefs.camRes() >= 1080 ? R.id.k_res_1080 : prefs.camRes() <= 480 ? R.id.k_res_480 : R.id.k_res_720);
        SeekBar q = v.findViewById(R.id.k_quality);
        TextView ql = v.findViewById(R.id.k_quality_label);
        q.setProgress((prefs.camQuality() - 30) / 5);
        ql.setText(getString(R.string.set_quality, prefs.camQuality()));
        SeekBar f = v.findViewById(R.id.k_fps);
        TextView fl = v.findViewById(R.id.k_fps_label);
        f.setProgress((prefs.camFps() - 10) / 5);
        fl.setText(getString(R.string.set_fps, prefs.camFps()));
        Switch mirror = v.findViewById(R.id.k_mirror);
        mirror.setChecked(prefs.camMirror());
        q.setOnSeekBarChangeListener(new Seek(p -> ql.setText(getString(R.string.set_quality, 30 + p * 5))));
        f.setOnSeekBarChangeListener(new Seek(p -> fl.setText(getString(R.string.set_fps, 10 + p * 5))));

        new AlertDialog.Builder(this)
                .setTitle(R.string.cam_settings_title)
                .setView(v)
                .setPositiveButton(R.string.done, (d, w) -> {
                    int id = res.getCheckedRadioButtonId();
                    int newRes = id == R.id.k_res_1080 ? 1080 : id == R.id.k_res_480 ? 480 : 720;
                    int newFps = 10 + f.getProgress() * 5;
                    boolean resChanged = newRes != prefs.camRes(), fpsChanged = newFps != prefs.camFps();
                    prefs.setCamRes(newRes);
                    prefs.setCamFps(newFps);
                    prefs.setCamQuality(30 + q.getProgress() * 5);
                    prefs.setCamMirror(mirror.isChecked());
                    if (resChanged || fpsChanged) {
                        closeCamera();
                        if (pickCamera()) openCamera();
                    }
                    if (resChanged && ws != null) {
                        // a new size needs a new session: the computer sets the webcam's size when it starts
                        ws.send("{\"t\":\"bye\"}");
                        retries = 0;
                        connect();
                    }
                })
                .setOnDismissListener(d -> immersive())
                .show();
    }

    private interface IntFn { void run(int v); }

    private static final class Seek implements SeekBar.OnSeekBarChangeListener {
        private final IntFn fn;
        Seek(IntFn fn) { this.fn = fn; }
        @Override public void onProgressChanged(SeekBar s, int p, boolean user) { fn.run(p); }
        @Override public void onStartTrackingTouch(SeekBar s) { }
        @Override public void onStopTrackingTouch(SeekBar s) { }
    }

    private final Runnable statsTick = new Runnable() {
        @Override public void run() {
            int fr = sentFrames.getAndSet(0);
            if (live && size != null) {
                int t = turn();
                boolean swap = t == 90 || t == 270;
                stats.setText(getString(R.string.cam_live, serverName.isEmpty() ? name : serverName,
                        swap ? size.getHeight() : size.getWidth(), swap ? size.getWidth() : size.getHeight(), fr));
            } else {
                stats.setText(R.string.cam_waiting);
            }
            ui.postDelayed(this, 1000);
        }
    };
}
