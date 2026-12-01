package app.overspan.viewer;

import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.hardware.usb.UsbAccessory;
import android.hardware.usb.UsbManager;
import android.os.ParcelFileDescriptor;

import java.io.FileDescriptor;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;

/**
 * USB cable without adb: Overspan on the computer switches this device into
 * USB accessory mode, Android offers to open this app, and the app starts a
 * {@link UsbMux} on the accessory.
 */
final class UsbAccess {
    static final String ACTION_PERMISSION = "app.overspan.viewer.USB_PERMISSION";

    private UsbAccess() { }

    /** Matches the strings the server sends (internal/aoa, aoa.Overspan) and res/xml/accessory_filter.xml. */
    static boolean isOurs(UsbAccessory a) {
        return a != null && "Overspan".equals(a.getManufacturer()) && "Overspan Viewer".equals(a.getModel());
    }

    static boolean linked() {
        UsbMux m = UsbMux.current;
        return m != null && !m.closed();
    }

    /** Opens an attached Overspan accessory, asking for permission first if needed. */
    static void check(Context ctx) {
        if (linked()) return;
        UsbManager um = ctx.getSystemService(UsbManager.class);
        UsbAccessory[] list = um == null ? null : um.getAccessoryList();
        if (list == null) return;
        for (UsbAccessory a : list) {
            if (!isOurs(a)) continue;
            if (um.hasPermission(a)) {
                open(ctx, a);
            } else {
                Intent i = new Intent(ACTION_PERMISSION).setPackage(ctx.getPackageName());
                PendingIntent pi = PendingIntent.getBroadcast(ctx, 0, i, PendingIntent.FLAG_MUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
                um.requestPermission(a, pi);
            }
            return;
        }
    }

    /** Starts the link. Permission must already be granted (it is when Android launched us for it). */
    static void open(Context ctx, UsbAccessory a) {
        if (linked() || !isOurs(a)) return;
        UsbManager um = ctx.getSystemService(UsbManager.class);
        ParcelFileDescriptor pfd;
        try {
            pfd = um.openAccessory(a);
        } catch (RuntimeException e) {
            return; // no permission, or another app holds it
        }
        if (pfd == null) return;
        FileDescriptor fd = pfd.getFileDescriptor();
        UsbMux m = new UsbMux(new FileInputStream(fd), new FileOutputStream(fd), pfd, null);
        UsbMux.current = m;
        Thread t = new Thread(() -> {
            try { m.start(Computer.USB_PORT); } catch (IOException e) { m.close(); }
        }, "usb-start");
        t.setDaemon(true);
        t.start();
    }
}
