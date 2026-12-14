package vn.otaslot;

import android.content.Context;
import android.os.Handler;
import android.os.Looper;
import android.util.AtomicFile;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.LinkedHashSet;
import java.util.Set;

final class Session {
    static final int XML_LIMIT = 2 * 1024 * 1024;

    static final class XmlDraft {
        final JSONObject file;
        final String encoding;
        final String original;
        volatile String text;

        XmlDraft(JSONObject file, String encoding, String text) {
            this.file = file;
            this.encoding = encoding;
            this.original = text;
            this.text = text;
        }
    }
    private static Session instance;
    final Handler main = new Handler(Looper.getMainLooper());
    final File work;
    final Set<String> selected = new LinkedHashSet<>();
    private final AtomicFile stateFile;
    private final Context context;

    volatile Runnable listener;
    volatile String stage = "empty";
    volatile String filename = "";
    volatile String message = "";
    volatile int progressPercent = -1;
    volatile String error = "";
    volatile boolean busy;
    volatile JSONArray apks = new JSONArray();
    volatile JSONArray apkTargets;
    volatile JSONArray addedApks = new JSONArray();
    volatile JSONArray partitions = new JSONArray();
    volatile JSONArray xmlFiles;
    volatile XmlDraft editor;
    volatile JSONObject plan = new JSONObject();
    volatile int imageCount;

    static synchronized Session get(Context context) {
        if (instance == null) instance = new Session(context.getApplicationContext());
        return instance;
    }

    private Session(Context context) {
        this.context = context;
        work = new File(context.getFilesDir(), "ota");
        stateFile = new AtomicFile(new File(context.getFilesDir(), "state.json"));
        if (!stateFile.getBaseFile().isFile()) return;
        try {
            JSONObject state = new JSONObject(new String(stateFile.readFully(), StandardCharsets.UTF_8));
            stage = state.getString("stage");
            filename = state.optString("filename");
            apks = state.getJSONArray("apks");
            apkTargets = state.optJSONArray("apk_targets");
            JSONArray additions = state.optJSONArray("added_apks");
            if (additions != null) addedApks = additions;
            partitions = state.getJSONArray("partitions");
            xmlFiles = state.optJSONArray("xml_files");
            plan = state.getJSONObject("plan");
            imageCount = state.optInt("image_count");
            if (("ready".equals(stage) || "done".equals(stage)) && plan.optInt("version") < 2) {
                stage = "review";
                plan = new JSONObject();
            }
            selected.addAll(context.getSharedPreferences("choices", 0).getStringSet("apks", java.util.Collections.emptySet()));
        } catch (IOException | JSONException failure) {
            stage = "empty";
            error = "Không đọc được phiên làm việc trước.";
        }
    }

    void signal() {
        main.post(() -> {
            Runnable callback = listener;
            if (callback != null) callback.run();
        });
    }

    void rememberSelection() {
        context.getSharedPreferences("choices", 0).edit()
            .putStringSet("apks", new LinkedHashSet<>(selected)).apply();
    }

    void save() throws IOException, JSONException {
        JSONObject state = new JSONObject();
        state.put("stage", stage);
        state.put("filename", filename);
        state.put("apks", apks);
        state.put("apk_targets", apkTargets);
        state.put("added_apks", addedApks);
        state.put("partitions", partitions);
        state.put("xml_files", xmlFiles);
        state.put("plan", plan);
        state.put("image_count", imageCount);
        write(stateFile, state.toString());
    }

    static void write(AtomicFile file, String value) throws IOException {
        FileOutputStream out = file.startWrite();
        try {
            out.write(value.getBytes(StandardCharsets.UTF_8));
            file.finishWrite(out);
        } catch (IOException failure) {
            file.failWrite(out);
            throw failure;
        }
    }

    static String key(JSONObject item) {
        return item.optString("partition") + "/" + item.optString("path");
    }

    File xmlEditFile(JSONObject item) throws IOException {
        File root = new File(work, "xml-edits").getCanonicalFile();
        File file = new File(root, key(item)).getCanonicalFile();
        if (!file.getPath().startsWith(root.getPath() + File.separator)) {
            throw new IOException("Đường dẫn XML không hợp lệ.");
        }
        return file;
    }

    JSONArray removals() {
        JSONArray items = new JSONArray();
        for (int i = 0; i < apks.length(); i++) {
            JSONObject item = apks.optJSONObject(i);
            if (item != null && selected.contains(key(item))) items.put(item);
        }
        return items;
    }
}
