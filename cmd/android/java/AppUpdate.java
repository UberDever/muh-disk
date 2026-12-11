package org.gioui;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.database.MatrixCursor;
import android.provider.OpenableColumns;
import android.net.Uri;
import android.os.ParcelFileDescriptor;
import android.provider.Settings;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileNotFoundException;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.StandardCopyOption;
import java.security.MessageDigest;
import java.util.Arrays;

public final class AppUpdate extends ContentProvider {
    private static final String APK = "muh-disk.apk";
    private static final String MIME = "application/vnd.android.package-archive";
    private static final String REPO = "UberDever/muh-disk";
    private static final int MAX_APK = 128 * 1024 * 1024;

    private static HttpURLConnection connect(String url) throws IOException {
        HttpURLConnection conn = (HttpURLConnection) new URL(url).openConnection();
        conn.setConnectTimeout(15000);
        conn.setReadTimeout(30000);
        conn.setRequestProperty("User-Agent", "muh-disk-updater");
        return conn;
    }

    private static JSONObject latest() throws Exception {
        HttpURLConnection conn = connect("https://api.github.com/repos/" + REPO + "/releases/latest");
        try (InputStream input = conn.getInputStream()) {
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            byte[] buf = new byte[8192];
            int n;
            while ((n = input.read(buf)) != -1) {
                if (out.size() + n > 1024 * 1024) throw new IOException("Release description too large");
                out.write(buf, 0, n);
            }
            return new JSONObject(new String(out.toByteArray(), StandardCharsets.UTF_8));
        } finally {
            conn.disconnect();
        }
    }

    // Called on the app's action worker after the user taps Update app.
    public static String check(Context ctx) throws Exception {
        JSONObject release = latest();
        String tag = release.getString("tag_name");
        if (!tag.matches("v[0-9]+\\.[0-9]+\\.[0-9]+")) throw new IOException("Unexpected release tag");
        PackageManager pm = ctx.getPackageManager();
        PackageInfo installed = pm.getPackageInfo(ctx.getPackageName(), PackageManager.GET_SIGNING_CERTIFICATES);
        if (tag.equals("v" + installed.versionName)) return "Already running " + tag;
        JSONArray assets = release.getJSONArray("assets");
        for (int i = 0; i < assets.length(); i++) {
            JSONObject asset = assets.getJSONObject(i);
            if (!APK.equals(asset.getString("name"))) continue;
            if (!pm.canRequestPackageInstalls()) {
                ctx.startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:" + ctx.getPackageName())).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
                return "Allow installs from muh disk, then tap Update app again";
            }
            File tmp = File.createTempFile("update-", ".apk", ctx.getCacheDir());
            try {
                download(tag, asset, tmp);
                PackageInfo apk = pm.getPackageArchiveInfo(tmp.getPath(), PackageManager.GET_SIGNING_CERTIFICATES);
                if (apk == null || !installed.packageName.equals(apk.packageName) ||
                        !tag.equals("v" + apk.versionName) || apk.signingInfo == null ||
                        !Arrays.equals(installed.signingInfo.getApkContentsSigners(), apk.signingInfo.getApkContentsSigners())) {
                    throw new IOException("Release package or signature does not match muh disk");
                }
                if (apk.getLongVersionCode() <= installed.getLongVersionCode()) return "Installed version is current";
                Files.move(tmp.toPath(), new File(ctx.getCacheDir(), APK).toPath(), StandardCopyOption.ATOMIC_MOVE);
                ctx.startActivity(new Intent(Intent.ACTION_VIEW).setDataAndType(uri(ctx), MIME)
                        .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_GRANT_READ_URI_PERMISSION));
                return "Opened Android installer for " + tag;
            } finally {
                tmp.delete();
            }
        }
        throw new IOException("The latest release has no " + APK);
    }

    private static void download(String tag, JSONObject asset, File tmp) throws Exception {
        long size = asset.getLong("size");
        if (size <= 0 || size > MAX_APK) throw new IOException("Unexpected APK size");
        MessageDigest hash = MessageDigest.getInstance("SHA-256");
        HttpURLConnection conn = connect("https://github.com/" + REPO + "/releases/download/" + tag + "/" + APK);
        try (InputStream input = conn.getInputStream(); FileOutputStream out = new FileOutputStream(tmp)) {
            long count = 0;
            byte[] buf = new byte[65536];
            int n;
            while ((n = input.read(buf)) != -1) {
                count += n;
                if (count > size) throw new IOException("APK larger than release asset");
                out.write(buf, 0, n);
                hash.update(buf, 0, n);
            }
            StringBuilder digest = new StringBuilder("sha256:");
            for (byte b : hash.digest()) digest.append(String.format(java.util.Locale.ROOT, "%02x", b));
            if (count != size || !digest.toString().equals(asset.getString("digest"))) {
                throw new IOException("Downloaded APK failed verification");
            }
        } finally {
            conn.disconnect();
        }
    }

    private static Uri uri(Context ctx) {
        return Uri.parse("content://" + ctx.getPackageName() + ".update/" + APK);
    }

    @Override public boolean onCreate() { return true; }
    @Override public String getType(Uri u) { return uri(getContext()).equals(u) ? MIME : null; }
    @Override public ParcelFileDescriptor openFile(Uri u, String mode) throws FileNotFoundException {
        if (!uri(getContext()).equals(u) || !"r".equals(mode)) throw new FileNotFoundException();
        return ParcelFileDescriptor.open(new File(getContext().getCacheDir(), APK), ParcelFileDescriptor.MODE_READ_ONLY);
    }
    @Override public Cursor query(Uri u, String[] projection, String s, String[] a, String o) {
        if (!uri(getContext()).equals(u)) return null;
        if (projection == null) projection = new String[]{OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE};
        MatrixCursor cursor = new MatrixCursor(projection, 1);
        MatrixCursor.RowBuilder row = cursor.newRow();
        for (String column : projection) {
            if (OpenableColumns.DISPLAY_NAME.equals(column)) row.add(APK);
            else if (OpenableColumns.SIZE.equals(column)) row.add(new File(getContext().getCacheDir(), APK).length());
            else row.add(null);
        }
        return cursor;
    }
    @Override public Uri insert(Uri u, ContentValues v) { throw new UnsupportedOperationException(); }
    @Override public int update(Uri u, ContentValues v, String s, String[] a) { throw new UnsupportedOperationException(); }
    @Override public int delete(Uri u, String s, String[] a) { throw new UnsupportedOperationException(); }
}
