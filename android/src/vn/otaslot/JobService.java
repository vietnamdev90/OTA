package vn.otaslot;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Intent;
import android.net.Uri;
import android.os.IBinder;
import android.os.ParcelFileDescriptor;
import android.os.PowerManager;
import android.os.SystemClock;
import android.util.AtomicFile;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.StandardCopyOption;
import java.util.Locale;

public final class JobService extends Service {
    private static final String CHANNEL = "ota-work";
    private static final int NOTIFICATION = 19;
    private Session session;
    private boolean running;
    private long lastPublished;
    private JSONObject openedXml;

    @Override public IBinder onBind(Intent intent) { return null; }

    @Override public void onCreate() {
        super.onCreate();
        session = Session.get(this);
        NotificationManager manager = getSystemService(NotificationManager.class);
        manager.createNotificationChannel(new NotificationChannel(CHANNEL, "Xử lý OTA", NotificationManager.IMPORTANCE_LOW));
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent == null) {
            stopSelf();
            return START_NOT_STICKY;
        }
        if (running) return START_NOT_STICKY;
        running = true;
        session.busy = true;
        session.error = "";
        session.progressPercent = -1;
        startForeground(NOTIFICATION, notification("Đang chuẩn bị"));
        Uri uri = intent.getData();
        String action = intent.getAction();
        String displayName = intent.getStringExtra("name");
        String selection = intent.getStringExtra("selection");
        new Thread(() -> runJob(action, uri, displayName, selection), "ota-worker").start();
        return START_NOT_STICKY;
    }

    private Notification notification(String text) {
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class),
            PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        return new Notification.Builder(this, CHANNEL)
            .setContentTitle("OTA Slot").setContentText(text).setSmallIcon(android.R.drawable.stat_sys_download)
            .setContentIntent(open).setOngoing(true).setOnlyAlertOnce(true)
            .setProgress(100, Math.max(0, session.progressPercent), session.progressPercent < 0).build();
    }

    private void status(String text) {
        status(text, 0, 0);
    }

    private void status(String text, long done, long total) {
        session.progressPercent = total > 0 ? (int) Math.min(100, 100.0 * done / total) : -1;
        if (total > 0) {
            text += String.format(Locale.ROOT, " · %d%% · %s / %s", session.progressPercent, formatSize(done), formatSize(total));
        }
        session.message = text;
        long now = SystemClock.elapsedRealtime();
        if (now - lastPublished < 250) return;
        lastPublished = now;
        getSystemService(NotificationManager.class).notify(NOTIFICATION, notification(text));
        session.signal();
    }

    private static String formatSize(long bytes) {
        if (bytes >= (1L << 30)) return String.format(Locale.ROOT, "%.2f GiB", bytes / (double) (1L << 30));
        return String.format(Locale.ROOT, "%.1f MiB", bytes / (double) (1L << 20));
    }
    private void runJob(String action, Uri uri, String displayName, String selection) {
        PowerManager.WakeLock wake = getSystemService(PowerManager.class)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "OTASlot:working");
        try {
            wake.acquire();
            if (!session.work.isDirectory() && !session.work.mkdirs()) throw new IOException("Không tạo được thư mục công việc.");
            switch (action == null ? "" : action) {
                case "import":
                    session.filename = displayName == null ? "OTA.zip" : displayName;
                    status("Đang kiểm tra quyền root");
                    ensureRoot();
                    unpackZip(uri);
                    session.stage = "raw";
                    session.save();
                    worker("inspect");
                    session.stage = "review";
                    break;
                case "inspect":
                    worker("inspect");
                    session.stage = "review";
                    break;
                case "inspect-xml":
                    worker("inspect-xml");
                    session.stage = "xml";
                    break;
                case "open-xml":
                    openXml(new JSONObject(selection));
                    break;
                case "save-xml":
                    saveXml();
                    break;
                case "build":
                    Session.write(new AtomicFile(new File(session.work, "selection.json")), selection);
                    worker("build");
                    session.stage = "ready";
                    break;
                case "flash":
                    worker("flash");
                    session.stage = "done";
                    break;
                case "clean":
                    worker("clean");
                    session.stage = "empty";
                    session.filename = "";
                    session.apks = new org.json.JSONArray();
                    session.partitions = new org.json.JSONArray();
                    session.xmlFiles = null;
                    session.editor = null;
                    session.plan = new JSONObject();
                    session.imageCount = 0;
                    break;
                default:
                    throw new IOException("Tác vụ không hợp lệ.");
            }
            if (!"open-xml".equals(action) && !"save-xml".equals(action)) session.save();
        } catch (Exception failure) {
            String detail = failure.getMessage();
            session.error = detail == null ? failure.getClass().getSimpleName() : detail;
        } finally {
            if (wake.isHeld()) wake.release();
            session.main.post(() -> {
                if ("empty".equals(session.stage) && "clean".equals(action)) {
                    session.selected.clear();
                    session.rememberSelection();
                }
                session.busy = false;
                running = false;
                session.message = "";
                session.progressPercent = -1;
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
                session.signal();
            });
        }
    }

    private void ensureRoot() throws Exception {
        Process process = new ProcessBuilder("su", "-c", "/system/bin/id -u").redirectErrorStream(true).start();
        String line;
        boolean root = false;
        try (BufferedReader reader = new BufferedReader(new InputStreamReader(process.getInputStream(), StandardCharsets.UTF_8))) {
            while ((line = reader.readLine()) != null) root |= "0".equals(line.trim());
        }
        if (process.waitFor() != 0 || !root) {
            throw new IOException("Cần cấp quyền root (su) cho OTA Slot trên thiết bị A/B.");
        }
    }

    private void openXml(JSONObject item) throws Exception {
        status("Đang mở tệp XML");
        openedXml = null;
        worker("open-xml", item.getString("partition"), item.getString("path"));
        if (openedXml == null) throw new IOException("Không đọc được nội dung XML.");
        File edit = session.xmlEditFile(item);
        String text = openedXml.getString("text");
        if (edit.isFile()) {
            if (edit.length() > Session.XML_LIMIT) throw new IOException("Bản sửa XML vượt giới hạn 2 MiB.");
            text = new String(Files.readAllBytes(edit.toPath()), StandardCharsets.UTF_8);
        }
        session.editor = new Session.XmlDraft(item, openedXml.getString("encoding"), text);
        openedXml = null;
    }

    private void saveXml() throws Exception {
        Session.XmlDraft editor = session.editor;
        if (editor == null) throw new IOException("Chưa mở tệp XML.");
        status("Đang kiểm tra và lưu XML");
        byte[] bytes = editor.text.getBytes(StandardCharsets.UTF_8);
        if (bytes.length > Session.XML_LIMIT) throw new IOException("Bản sửa XML vượt giới hạn 2 MiB.");
        File destination = session.xmlEditFile(editor.file);
        File parent = destination.getParentFile();
        if (!parent.isDirectory() && !parent.mkdirs()) throw new IOException("Không tạo được thư mục lưu XML.");
        File draft = new File(session.work, "xml-draft");
        try {
            try (FileOutputStream out = new FileOutputStream(draft)) {
                out.write(bytes);
                out.getFD().sync();
            }
            worker("validate-xml", editor.encoding);
            Files.move(draft.toPath(), destination.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
            session.editor = null;
        } finally {
            Files.deleteIfExists(draft.toPath());
        }
    }

    private void unpackZip(Uri uri) throws Exception {
        if (uri == null) throw new IOException("Chưa chọn ZIP OTA.");
        status("Đang mở ZIP OTA");
        ParcelFileDescriptor descriptor;
        try {
            descriptor = getContentResolver().openFileDescriptor(uri, "r");
        } catch (IOException streamOnly) {
            descriptor = null;
        }
        long length = 0;
        if (descriptor != null) {
            try (ParcelFileDescriptor fd = descriptor) {
                length = fd.getStatSize();
                if (length > 0 && worker("unpack-fd", android.os.Process.myPid() + ":" + fd.getFd())) return;
            }
        }
        importZip(uri, length);
        worker("unpack");
    }

    private void importZip(Uri uri, long length) throws IOException {
        status("Đang sao chép ZIP OTA", 0, length);
        File temp = new File(session.work, "ota.zip.part");
        File zip = new File(session.work, "ota.zip");
        try {
            try (InputStream in = getContentResolver().openInputStream(uri); FileOutputStream out = new FileOutputStream(temp)) {
                if (in == null) throw new IOException("Không mở được ZIP OTA từ bộ chọn tệp.");
                byte[] buffer = new byte[1024 * 1024];
                long total = 0;
                long reported = SystemClock.elapsedRealtime();
                int read;
                while ((read = in.read(buffer)) != -1) {
                    out.write(buffer, 0, read);
                    total += read;
                    long now = SystemClock.elapsedRealtime();
                    if (now - reported >= 1000) {
                        if (length > 0) status("Đang sao chép ZIP OTA", total, length);
                        else status("Đang sao chép ZIP OTA · " + formatSize(total));
                        reported = now;
                    }
                }
                out.getFD().sync();
            }
            Files.move(temp.toPath(), zip.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
        } finally {
            Files.deleteIfExists(temp.toPath());
        }
    }

    private boolean worker(String action, String... arguments) throws Exception {
        String binary = new File(getApplicationInfo().nativeLibraryDir, "libotaworker.so").getAbsolutePath();
        if (!new File(binary).canExecute()) throw new IOException("Bộ xử lý OTA yêu cầu Android ARM64.");
        String path = session.work.getAbsolutePath();
        String command = "exec " + quoted(binary) + " " + quoted(action) + " " + quoted(path);
        for (String argument : arguments) command += " " + quoted(argument);
        Process process = new ProcessBuilder("su", "-c", command).redirectErrorStream(true).start();
        String detail = "";
        boolean fallback = false;
        try (BufferedReader reader = new BufferedReader(new InputStreamReader(process.getInputStream(), StandardCharsets.UTF_8))) {
            String line;
            while ((line = reader.readLine()) != null) {
                JSONObject event;
                try {
                    event = new JSONObject(line);
                } catch (org.json.JSONException invalid) {
                    if (!line.trim().isEmpty()) detail = line;
                    continue;
                }
                switch (event.optString("event")) {
                    case "progress": status(event.optString("message"), event.optLong("done"), event.optLong("total")); break;
                    case "zip_fallback": fallback = true; break;
                    case "error": detail = event.optString("message"); break;
                    case "review":
                        session.apks = event.getJSONArray("apks");
                        session.partitions = event.getJSONArray("partitions");
                        session.imageCount = event.getInt("image_count");
                        break;
                    case "xml_review": session.xmlFiles = event.getJSONArray("files"); break;
                    case "xml_text": openedXml = event; break;
                    case "ready": session.plan = event.getJSONObject("plan"); break;
                }
            }
        }
        int exit = process.waitFor();
        if (exit != 0) {
            if (detail.isEmpty()) detail = "Kiểm tra quyền root (su) của ứng dụng.";
            throw new IOException(detail);
        }
        return !fallback;
    }

    private static String quoted(String text) { return "'" + text.replace("'", "'\"'\"'") + "'"; }
}
