package vn.otaslot;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.res.ColorStateList;
import android.database.Cursor;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.net.Uri;
import android.os.Bundle;
import android.provider.OpenableColumns;
import android.text.Editable;
import android.text.InputType;
import android.text.TextWatcher;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ProgressBar;
import android.widget.ScrollView;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.function.Consumer;

public final class MainActivity extends Activity {
    private static final int PICK_ZIP = 101;
    private static final int PICK_APK = 102;
    private static final int PAGE_SIZE = 25;
    private static final int BG = Color.rgb(13, 19, 27);
    private static final int SURFACE = Color.rgb(22, 32, 43);
    private static final int LINE = Color.rgb(40, 57, 72);
    private static final int TEXT = Color.rgb(235, 244, 249);
    private static final int MUTED = Color.rgb(163, 183, 199);
    private static final int ACCENT = Color.rgb(113, 227, 205);
    private static final int ACCENT_DARK = Color.rgb(12, 42, 39);
    private static final int WARNING = Color.rgb(255, 193, 132);

    private Session session;
    private LinearLayout body;
    private LinearLayout apkRows;
    private TextView selectedCount;
    private String query = "";
    private int page;
    private JSONObject pendingApkTarget;
    private String xmlQuery = "";
    private int xmlPage;
    private LinearLayout xmlRows;
    private EditText xmlInput;
    private Session.XmlDraft shownEditor;
    private final Runnable onSessionChange = this::draw;

    @Override public void onCreate(Bundle saved) {
        super.onCreate(saved);
        session = Session.get(this);
        if (saved != null) {
            query = saved.getString("query", "");
            page = saved.getInt("page", 0);
            String apkTarget = saved.getString("apk_target");
            if (apkTarget != null) {
                try { pendingApkTarget = new JSONObject(apkTarget); } catch (org.json.JSONException ignored) {}
            }
            xmlQuery = saved.getString("xml_query", "");
            xmlPage = saved.getInt("xml_page", 0);
        }
        draw();
    }

    @Override public void onStart() {
        super.onStart();
        session.listener = onSessionChange;
        draw();
    }

    @Override public void onStop() {
        captureXmlDraft();
        if (session.listener == onSessionChange) session.listener = null;
        super.onStop();
    }

    @Override protected void onSaveInstanceState(Bundle out) {
        captureXmlDraft();
        out.putString("query", query);
        out.putInt("page", page);
        if (pendingApkTarget != null) out.putString("apk_target", pendingApkTarget.toString());
        out.putString("xml_query", xmlQuery);
        out.putInt("xml_page", xmlPage);
        super.onSaveInstanceState(out);
    }

    private void draw() {
        xmlInput = null;
        shownEditor = null;
        ScrollView scroll = new ScrollView(this);
        scroll.setFillViewport(true);
        scroll.setBackgroundColor(BG);
        body = column();
        body.setPadding(dp(22), dp(19), dp(22), dp(32));
        body.setFocusableInTouchMode(true);
        scroll.addView(body);
        setContentView(scroll);

        LinearLayout brand = row();
        ImageView icon = new ImageView(this);
        icon.setImageResource(R.drawable.ic_ota);
        brand.addView(icon, new LinearLayout.LayoutParams(dp(46), dp(46)));
        TextView name = label("OTA Slot", 21, TEXT, true);
        LinearLayout.LayoutParams nameParams = new LinearLayout.LayoutParams(0, -2, 1);
        nameParams.setMarginStart(dp(12));
        brand.addView(name, nameParams);
        add(body, brand, 0);

        int step = 0;
        if ("raw".equals(session.stage) || "review".equals(session.stage)) step = 1;
        if ("xml".equals(session.stage)) step = 2;
        if ("ready".equals(session.stage) || "done".equals(session.stage)) step = 3;
        LinearLayout steps = row();
        String[] labels = {"ZIP OTA", "Chọn APK", "Chỉnh XML", "Ghi slot"};
        for (int i = 0; i < labels.length; i++) {
            TextView chip = label(labels[i], 12, i <= step ? ACCENT : MUTED, i == step);
            chip.setGravity(Gravity.CENTER);
            chip.setPadding(dp(6), dp(9), dp(6), dp(9));
            chip.setBackground(shape(i == step ? ACCENT_DARK : SURFACE, i == step ? ACCENT : LINE, 12));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0, -2, 1);
            if (i > 0) lp.setMarginStart(dp(7));
            steps.addView(chip, lp);
        }
        add(body, steps, 23);

        if (session.busy) {
            showBusy();
            return;
        }
        if (!session.error.isEmpty()) {
            TextView error = label(session.error, 14, WARNING, false);
            error.setPadding(dp(14), dp(12), dp(14), dp(12));
            error.setBackground(shape(Color.rgb(47, 34, 29), Color.rgb(105, 72, 53), 13));
            error.setTextIsSelectable(true);
            add(body, error, 16);
        }
        switch (session.stage) {
            case "raw": showRaw(); break;
            case "review": showReview(); break;
            case "xml":
                if (session.editor == null) showXmlFiles();
                else showXmlEditor(session.editor);
                break;
            case "ready": showPlan(false); break;
            case "done": showPlan(true); break;
            default: showImport(); break;
        }
    }

    private void showImport() {
        title("Chọn gói OTA", "Mở ZIP có payload.bin. OTA incremental dùng dữ liệu gốc từ slot đang chạy khi bản vá cần.");
        LinearLayout card = card();
        add(card, label("Gói cập nhật Android", 17, TEXT, true), 0);
        add(card, label("Hỗ trợ điện thoại ARM64 đã root, dùng hai slot A/B.", 14, MUTED, false), 8);
        add(card, button("Chọn file ZIP", true, this::pickZip), 17);
        add(body, card, 21);
        if (!session.error.isEmpty()) addReset();
    }

    private void showRaw() {
        title("Quét phân vùng", "Ảnh đã được tách. Cấp quyền root để mở ảnh và quét APK.");
        add(body, fileCard(session.filename, "ZIP OTA"), 17);
        add(body, button("Quét lại APK", true, () -> job("inspect", null, null, null)), 14);
        addReset();
    }

    private void showBusy() {
        title("Đang xử lý", "Tiến trình tiếp tục khi ứng dụng chạy nền.");
        LinearLayout card = card();
        if (!session.filename.isEmpty()) add(card, label(session.filename, 16, TEXT, true), 0);
        ProgressBar bar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
        int percent = session.progressPercent;
        bar.setIndeterminate(percent < 0);
        if (percent >= 0) bar.setProgress(percent);
        bar.setProgressTintList(ColorStateList.valueOf(ACCENT));
        bar.setIndeterminateTintList(ColorStateList.valueOf(ACCENT));
        add(card, bar, 13);
        add(card, label(session.message.isEmpty() ? "Đang chuẩn bị" : session.message, 14, MUTED, false), 12);
        add(body, card, 20);
    }

    private void showReview() {
        String scope = session.imageCount == 0 ? "" : session.imageCount + " ảnh OTA · ";
        if (session.partitions.length() == 0) {
            title("Chuẩn bị ghi OTA", "Sẽ dùng toàn bộ ảnh gốc từ payload.bin.");
            add(body, fileCard(session.filename, session.imageCount + " ảnh OTA"), 16);
            add(body, button("Chuẩn bị ghi toàn bộ OTA", true, () -> job("build", null, null, "[]")), 16);
            addReset();
            return;
        }
        title("Chọn APK", "Đánh dấu APK cần gỡ trong app, priv-app và del-app.");
        add(body, fileCard(session.filename, scope + session.partitions.length() + " phân vùng quét · " + session.apks.length() + " APK"), 16);
        if (session.apkTargets == null) {
            add(body, button("Quét lại APK", true, () -> job("inspect", null, null, null)), 16);
            addReset();
            return;
        }

        if (session.apkTargets.length() > 0) {
            add(body, button("Thêm APK", false, this::chooseApkTarget), 13);
        }
        showAddedApks();
        add(body, button("Tiếp tục đến XML", true, this::enterXml), 13);

        add(body, searchField("Tìm theo tên APK hoặc phân vùng", query, text -> {
            query = text;
            page = 0;
            renderRows();
        }), 15);

        selectedCount = label("", 13, ACCENT, true);
        add(body, selectedCount, 12);
        apkRows = column();
        add(body, apkRows, 9);
        addReset();
        renderRows();
    }

    private void renderRows() {
        apkRows.removeAllViews();
        List<JSONObject> filtered = matchingItems(session.apks, query);
        int pages = Math.max(1, (filtered.size() + PAGE_SIZE - 1) / PAGE_SIZE);
        page = Math.min(page, pages - 1);
        if (filtered.isEmpty()) {
            add(apkRows, label(session.apks.length() == 0 ? "Không tìm thấy APK trong app, priv-app hoặc del-app." : "Không có APK khớp tìm kiếm.", 14, MUTED, false), 7);
        }
        for (int i = page * PAGE_SIZE; i < Math.min(filtered.size(), (page + 1) * PAGE_SIZE); i++) {
            JSONObject item = filtered.get(i);
            String key = Session.key(item);
            String path = item.optString("path");
            String filename = path.substring(path.lastIndexOf('/') + 1);
            LinearLayout entry = row();
            entry.setBackground(new RippleDrawable(ColorStateList.valueOf(0x2269DCC4), shape(SURFACE, LINE, 11), null));
            entry.setPadding(dp(10), dp(4), dp(12), dp(4));
            CheckBox box = new CheckBox(this);
            box.setContentDescription("Gỡ " + key);
            box.setChecked(session.selected.contains(key));
            box.setButtonTintList(new ColorStateList(
                new int[][] {new int[] {android.R.attr.state_checked}, new int[] {}}, new int[] {ACCENT, MUTED}));
            entry.addView(box, new LinearLayout.LayoutParams(dp(45), dp(50)));
            LinearLayout text = column();
            add(text, label(filename, 15, TEXT, true), 0);
            add(text, label(key, 12, MUTED, false), 3);
            entry.addView(text, new LinearLayout.LayoutParams(0, -2, 1));
            entry.setOnClickListener(v -> box.setChecked(!box.isChecked()));
            box.setOnCheckedChangeListener((view, checked) -> {
                if (checked) session.selected.add(key);
                else session.selected.remove(key);
                session.rememberSelection();
                updateCount();
            });
            add(apkRows, entry, 5);
        }
        addPager(apkRows, page, pages, () -> { page--; renderRows(); }, () -> { page++; renderRows(); });
        updateCount();
    }

    private void updateCount() {
        selectedCount.setText(session.selected.size() + " APK chọn gỡ");
    }

    private void showAddedApks() {
        JSONArray added = session.addedApks;
        if (added.length() == 0) return;
        LinearLayout summary = card();
        add(summary, label(added.length() + " APK sẽ thêm", 15, ACCENT, true), 0);
        for (int i = 0; i < added.length(); i++) {
            JSONObject item = added.optJSONObject(i);
            if (item == null) continue;
            String name = item.optString("name", "APK");
            String packageName = item.optString("package");
            LinearLayout entry = row();
            LinearLayout detail = column();
            add(detail, label(name, 14, TEXT, true), 0);
            add(detail, label(Session.key(item) + "/" + packageName + "/" + packageName + ".apk", 12, MUTED, false), 3);
            entry.addView(detail, new LinearLayout.LayoutParams(0, -2, 1));
            Button remove = button("Bỏ", false, () -> new AlertDialog.Builder(this)
                .setTitle("Bỏ APK đã chọn thêm?").setMessage(name)
                .setNegativeButton("Hủy", null)
                .setPositiveButton("Bỏ", (dialog, which) -> job("remove-added-apk", null, null, item.optString("id")))
                .show());
            entry.addView(remove);
            add(summary, entry, 8);
        }
        add(body, summary, 9);
    }

    private void chooseApkTarget() {
        JSONArray targets = session.apkTargets;
        if (targets == null || targets.length() == 0) return;
        List<JSONObject> folders = matchingItems(targets, "");
        String[] entries = new String[folders.size()];
        for (int i = 0; i < folders.size(); i++) entries[i] = Session.key(folders.get(i));
        new AlertDialog.Builder(this)
            .setTitle("Thư mục đích cho APK")
            .setItems(entries, (dialog, index) -> {
                pendingApkTarget = folders.get(index);
                pickDocument(PICK_APK, "application/vnd.android.package-archive", "application/octet-stream");
            })
            .setNegativeButton("Hủy", null)
            .show();
    }

    private void enterXml() {
        if (session.xmlFiles == null) job("inspect-xml", null, null, null);
        else changeStage("xml");
    }

    private void changeStage(String stage) {
        String previous = session.stage;
        session.stage = stage;
        session.error = "";
        try {
            session.save();
        } catch (Exception failure) {
            session.stage = previous;
            session.error = "Không lưu được bước hiện tại: " + failure.getMessage();
        }
        draw();
    }

    private void showXmlFiles() {
        JSONArray files = session.xmlFiles;
        int count = files == null ? 0 : files.length();
        title("Chỉnh file XML", "Chọn tệp trong etc/config hoặc etc/extension để chỉnh sửa.");
        String apkSummary = session.selected.size() + " APK chọn gỡ";
        if (session.addedApks.length() > 0) apkSummary += " · " + session.addedApks.length() + " APK sẽ thêm";
        add(body, label(count + " tệp XML · " + apkSummary, 13, MUTED, true), 13);
        add(body, button("Tạo ảnh EXT4", true, () -> job("build", null, null, session.removals().toString())), 15);
        add(body, button("Quay lại chọn APK", false, this::returnToApks), 7);
        if (count == 0) {
            add(body, label("Không tìm thấy tệp XML trong hai thư mục này.", 14, MUTED, false), 16);
        } else {
            add(body, searchField("Tìm theo tên hoặc đường dẫn XML", xmlQuery, text -> {
                xmlQuery = text;
                xmlPage = 0;
                renderXmlRows();
            }), 15);
            xmlRows = column();
            add(body, xmlRows, 9);
            renderXmlRows();
        }
        addReset();
    }

    private void renderXmlRows() {
        xmlRows.removeAllViews();
        List<JSONObject> filtered = matchingItems(session.xmlFiles, xmlQuery);
        int pages = Math.max(1, (filtered.size() + PAGE_SIZE - 1) / PAGE_SIZE);
        xmlPage = Math.min(xmlPage, pages - 1);
        if (filtered.isEmpty()) {
            add(xmlRows, label("Không có tệp XML khớp tìm kiếm.", 14, MUTED, false), 7);
        }
        for (int i = xmlPage * PAGE_SIZE; i < Math.min(filtered.size(), (xmlPage + 1) * PAGE_SIZE); i++) {
            JSONObject item = filtered.get(i);
            LinearLayout entry = card();
            entry.setBackground(new RippleDrawable(ColorStateList.valueOf(0x2269DCC4), shape(SURFACE, LINE, 12), null));
            add(entry, label(basename(item), 15, TEXT, true), 0);
            add(entry, label(Session.key(item), 12, MUTED, false), 4);
            boolean saved = false;
            try { saved = session.xmlEditFile(item).isFile(); } catch (java.io.IOException ignored) {}
            if (saved) add(entry, label("Đã lưu", 12, ACCENT, true), 4);
            if (item.optLong("bytes") > Session.XML_LIMIT) {
                add(entry, label("Vượt giới hạn chỉnh sửa 2 MiB", 12, WARNING, false), 4);
            } else {
                entry.setFocusable(true);
                entry.setOnClickListener(view -> job("open-xml", null, null, item.toString()));
            }
            add(xmlRows, entry, 6);
        }
        addPager(xmlRows, xmlPage, pages, () -> { xmlPage--; renderXmlRows(); }, () -> { xmlPage++; renderXmlRows(); });
    }

    private EditText searchField(String hint, String value, Consumer<String> changed) {
        EditText search = new EditText(this);
        search.setTextColor(TEXT);
        search.setHintTextColor(MUTED);
        search.setTextSize(15);
        search.setSingleLine(true);
        search.setHint(hint);
        search.setPadding(dp(13), dp(10), dp(13), dp(10));
        search.setBackground(shape(SURFACE, LINE, 12));
        search.setText(value);
        search.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
            @Override public void onTextChanged(CharSequence s, int start, int before, int count) {
                changed.accept(s.toString());
            }
            @Override public void afterTextChanged(Editable s) {}
        });
        return search;
    }

    private List<JSONObject> matchingItems(JSONArray items, String query) {
        String term = query.trim().toLowerCase(Locale.ROOT);
        List<JSONObject> filtered = new ArrayList<>();
        for (int i = 0; i < items.length(); i++) {
            JSONObject item = items.optJSONObject(i);
            if (item != null && Session.key(item).toLowerCase(Locale.ROOT).contains(term)) filtered.add(item);
        }
        return filtered;
    }

    private void addPager(LinearLayout parent, int current, int pages, Runnable previous, Runnable forward) {
        if (pages <= 1) return;
        LinearLayout pager = row();
        Button before = button("Trước", false, previous);
        before.setEnabled(current > 0);
        pager.addView(before);
        TextView index = label((current + 1) + " / " + pages, 13, MUTED, true);
        index.setGravity(Gravity.CENTER);
        pager.addView(index, new LinearLayout.LayoutParams(0, -2, 1));
        Button next = button("Tiếp", false, forward);
        next.setEnabled(current < pages - 1);
        pager.addView(next);
        add(parent, pager, 9);
    }

    private static String basename(JSONObject item) {
        String path = item.optString("path");
        return path.substring(path.lastIndexOf('/') + 1);
    }

    private void showXmlEditor(Session.XmlDraft editor) {
        title(basename(editor.file), Session.key(editor.file));
        LinearLayout controls = row();
        Button back = button("Danh sách XML", false, this::leaveXmlEditor);
        controls.addView(back, new LinearLayout.LayoutParams(0, -2, 1));
        Button save = button("Lưu XML", true, () -> {
            captureXmlDraft();
            job("save-xml", null, null, null);
        });
        LinearLayout.LayoutParams right = new LinearLayout.LayoutParams(0, -2, 1);
        right.setMarginStart(dp(8));
        controls.addView(save, right);
        add(body, controls, 15);

        EditText input = new EditText(this);
        input.setTextColor(TEXT);
        input.setTextSize(14);
        input.setTypeface(Typeface.MONOSPACE);
        input.setGravity(Gravity.TOP | Gravity.START);
        input.setTextDirection(View.TEXT_DIRECTION_LTR);
        input.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        input.setMinLines(13);
        input.setMaxLines(19);
        input.setVerticalScrollBarEnabled(true);
        input.setPadding(dp(12), dp(10), dp(12), dp(10));
        input.setBackground(shape(SURFACE, LINE, 12));
        input.setText(editor.text);
        input.setContentDescription("Nội dung XML");
        input.setOnTouchListener((view, event) -> {
            if (view.isFocused() && (view.canScrollVertically(1) || view.canScrollVertically(-1))) {
                view.getParent().requestDisallowInterceptTouchEvent(true);
            }
            return false;
        });
        xmlInput = input;
        shownEditor = editor;
        add(body, input, 12);
    }

    private void captureXmlDraft() {
        if (xmlInput != null && shownEditor != null && shownEditor == session.editor) {
            shownEditor.text = xmlInput.getText().toString();
        }
    }

    private void leaveXmlEditor() {
        captureXmlDraft();
        Session.XmlDraft editor = session.editor;
        if (editor == null || session.busy) return;
        Runnable close = () -> {
            session.editor = null;
            session.error = "";
            draw();
        };
        if (editor.original.equals(editor.text)) {
            close.run();
        } else {
            new AlertDialog.Builder(this)
                .setTitle("Bỏ nội dung chưa lưu?")
                .setNegativeButton("Tiếp tục sửa", null)
                .setPositiveButton("Bỏ", (dialog, which) -> close.run())
                .show();
        }
    }

    @Override public void onBackPressed() {
        if (session.editor != null && !session.busy) leaveXmlEditor();
        else if ("xml".equals(session.stage) && !session.busy) returnToApks();
        else super.onBackPressed();
    }

    private void returnToApks() {
        if (session.apkTargets == null) job("inspect", null, null, null);
        else changeStage("review");
    }

    private void showPlan(boolean done) {
        JSONObject plan = session.plan;
        String active = plan.optString("active", "?").toUpperCase(Locale.ROOT);
        String slot = plan.optString("slot", "?").toUpperCase(Locale.ROOT);
        JSONArray images = plan.optJSONArray("images");
        int count = images == null ? 0 : images.length();
        title(done ? "Đã ghi slot " + slot : "Toàn bộ ảnh OTA đã sẵn sàng",
              done ? "Đã đọc lại và xác minh SHA-256 của " + count + " ảnh đã ghi."
                   : "Đích ghi là slot " + slot + ". Điện thoại đang chạy slot " + active + ".");
        LinearLayout slots = row();
        for (int i = 0; i < 2; i++) {
            LinearLayout item = card();
            add(item, label(i == 0 ? "ĐANG CHẠY" : "ĐÍCH GHI", 11, i == 0 ? MUTED : ACCENT, true), 0);
            add(item, label(i == 0 ? active : slot, 32, TEXT, true), 5);
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0, -2, 1);
            if (i == 1) lp.setMarginStart(dp(8));
            slots.addView(item, lp);
        }
        add(body, slots, 16);
        if (!done) {
            add(body, label("Ảnh đã sửa có thể không vượt qua AVB. Chỉ ghi khi có cách khôi phục slot đích.", 14, WARNING, false), 14);
            add(body, button("Flash toàn bộ vào slot " + slot, true, () -> confirmFlash(slot, count)), 14);
            if (session.partitions.length() != 0) {
                add(body, button("Quay lại chỉnh XML", false, this::enterXml), 7);
            }
        } else {
            add(body, label("Slot " + active + " vẫn đang hoạt động.", 14, MUTED, false), 12);
        }
        if (images != null) {
            LinearLayout summary = card();
            add(summary, label(count + " ảnh phân vùng", 17, TEXT, true), 0);
            for (int i = 0; i < images.length(); i++) {
                JSONObject image = images.optJSONObject(i);
                if (image == null) continue;
                LinearLayout line = row();
                LinearLayout partition = column();
                add(partition, label(image.optString("name") + "_" + slot.toLowerCase(Locale.ROOT), 14, TEXT, false), 0);
                add(partition, label(image.optBoolean("rebuilt") ? "EXT4 tạo lại" : "Ảnh OTA gốc", 12, MUTED, false), 2);
                line.addView(partition, new LinearLayout.LayoutParams(0, -2, 1));
                TextView size = label(formatBytes(image.optLong("image_bytes")), 13, MUTED, false);
                line.addView(size);
                add(summary, line, 10);
            }
            add(body, summary, 17);
        }
        addReset();
    }

    private void confirmFlash(String slot, int count) {
        new AlertDialog.Builder(this)
            .setTitle("Ghi đè slot " + slot + "?")
            .setMessage("Toàn bộ " + count + " ảnh trong OTA sẽ được ghi vào slot " + slot + ", dùng bản EXT4 đã tạo lại cho những phân vùng đã xử lý. Ảnh sửa đổi có thể bị AVB từ chối khi khởi động.")
            .setNegativeButton("Hủy", null)
            .setPositiveButton("Ghi slot " + slot, (dialog, which) -> job("flash", null, null, null))
            .show();
    }

    private void addReset() {
        add(body, button("Xóa phiên làm việc", false, () -> new AlertDialog.Builder(this)
            .setTitle("Xóa phiên làm việc?")
            .setMessage("Các tệp và ảnh tạm của OTA Slot sẽ bị xóa khỏi bộ nhớ ứng dụng.")
            .setNegativeButton("Hủy", null)
            .setPositiveButton("Xóa", (dialog, which) -> job("clean", null, null, null))
            .show()), 14);
    }

    private void pickZip() {
        pickDocument(PICK_ZIP, "application/zip", "application/x-zip-compressed", "application/octet-stream");
    }

    private void pickDocument(int request, String... mimeTypes) {
        Intent pick = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        pick.setType("*/*");
        pick.addCategory(Intent.CATEGORY_OPENABLE);
        pick.putExtra(Intent.EXTRA_MIME_TYPES, mimeTypes);
        pick.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
        startActivityForResult(pick, request);
    }

    @Override protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request != PICK_ZIP && request != PICK_APK) return;
        JSONObject target = pendingApkTarget;
        if (request == PICK_APK) pendingApkTarget = null;
        if (result != RESULT_OK || data == null || data.getData() == null) return;
        Uri uri = data.getData();
        String displayName = request == PICK_ZIP ? "OTA.zip" : null;
        try (Cursor cursor = getContentResolver().query(uri, new String[] {OpenableColumns.DISPLAY_NAME}, null, null, null)) {
            if (cursor != null && cursor.moveToFirst() && cursor.getString(0) != null) displayName = cursor.getString(0);
        }
        if (request == PICK_ZIP) job("import", uri, displayName, null);
        else if (target != null) job("add-apk", uri, displayName, target.toString());
    }

    private void job(String action, Uri uri, String name, String selection) {
        if (session.busy) return;
        session.busy = true;
        session.error = "";
        session.message = "Đang chuẩn bị";
        Intent intent = new Intent(this, JobService.class).setAction(action);
        if (uri != null) intent.setData(uri).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
        if (name != null) intent.putExtra("name", name);
        if (selection != null) intent.putExtra("selection", selection);
        try {
            startForegroundService(intent);
        } catch (RuntimeException failure) {
            session.busy = false;
            session.error = "Không khởi động được tác vụ OTA: " + failure.getMessage();
        }
        draw();
    }

    private LinearLayout fileCard(String name, String detail) {
        LinearLayout item = card();
        add(item, label(name.isEmpty() ? "Gói OTA" : name, 16, TEXT, true), 0);
        add(item, label(detail, 13, MUTED, false), 5);
        return item;
    }

    private void title(String heading, String desc) {
        add(body, label(heading, 30, TEXT, true), 24);
        add(body, label(desc, 15, MUTED, false), 6);
    }

    private LinearLayout card() {
        LinearLayout card = column();
        card.setBackground(shape(SURFACE, LINE, 16));
        card.setPadding(dp(15), dp(14), dp(15), dp(14));
        return card;
    }

    private Button button(String text, boolean primary, Runnable action) {
        Button button = new Button(this);
        button.setAllCaps(false);
        button.setText(text);
        button.setTextSize(15);
        button.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        button.setTextColor(primary ? ACCENT_DARK : ACCENT);
        button.setMinHeight(dp(48));
        button.setPadding(dp(14), dp(8), dp(14), dp(8));
        button.setBackground(new RippleDrawable(ColorStateList.valueOf(0x447FB6B0),
            shape(primary ? ACCENT : SURFACE, primary ? 0 : LINE, 12), null));
        button.setOnClickListener(view -> action.run());
        return button;
    }

    private TextView label(String text, int size, int color, boolean strong) {
        TextView view = new TextView(this);
        view.setText(text);
        view.setTextSize(size);
        view.setTextColor(color);
        view.setTypeface(Typeface.create(strong ? "sans-serif-medium" : "sans-serif", Typeface.NORMAL));
        view.setLineSpacing(dp(2), 1);
        return view;
    }

    private LinearLayout column() {
        LinearLayout layout = new LinearLayout(this);
        layout.setOrientation(LinearLayout.VERTICAL);
        return layout;
    }

    private LinearLayout row() {
        LinearLayout layout = new LinearLayout(this);
        layout.setOrientation(LinearLayout.HORIZONTAL);
        layout.setGravity(Gravity.CENTER_VERTICAL);
        return layout;
    }

    private void add(LinearLayout parent, View view, int margin) {
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(-1, -2);
        params.topMargin = dp(margin);
        parent.addView(view, params);
    }

    private GradientDrawable shape(int color, int border, int radius) {
        GradientDrawable shape = new GradientDrawable();
        shape.setColor(color);
        shape.setCornerRadius(dp(radius));
        if (border != 0) shape.setStroke(dp(1), border);
        return shape;
    }

    private String formatBytes(long bytes) {
        if (bytes >= 1073741824L) return String.format(Locale.ROOT, "%.2f GiB", bytes / 1073741824.0);
        if (bytes < 1024) return bytes + " B";
        if (bytes < 1048576) return String.format(Locale.ROOT, "%.1f KiB", bytes / 1024.0);
        return String.format(Locale.ROOT, "%.1f MiB", bytes / 1048576.0);
    }

    private int dp(int value) { return Math.round(value * getResources().getDisplayMetrics().density); }
}
