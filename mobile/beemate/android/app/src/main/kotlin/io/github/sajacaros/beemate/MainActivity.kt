package io.github.sajacaros.beemate

import android.content.ActivityNotFoundException
import android.content.ContentValues
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.provider.MediaStore
import android.provider.OpenableColumns
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel
import java.io.File
import java.io.IOException
import kotlin.concurrent.thread

/**
 * 받은 파일을 공용 저장소에 넣고(MediaStore) 여는 채널 `beemate/media`.
 *
 * - 사진 → Pictures/BeeMate, 동영상 → Movies/BeeMate(갤러리에 바로 보인다), 그 밖 → Download/BeeMate.
 * - 앱이 만든 항목이라 Android 10+ 에서는 저장 권한이 필요 없다. 9 이하는 앱 전용 폴더에 둔다.
 * - 같은 이름이 있으면 MediaStore 가 "이름 (1).jpg" 처럼 바꾼다.
 */
class MainActivity : FlutterActivity() {
    // ── 공유 메뉴로 받은 파일 ────────────────────────────────────────────────
    // 받은 content:// uri 를 이 앱 캐시에 복사해 경로로 넘긴다. 플러그인(receive_sharing_intent)은 파일 앱에서 공유한
    // 문서를 복사하지 않고 /storage/emulated/0/... 경로를 그대로 넘겨, Android 11+ 에서는 크기만 보이고 읽기가
    // 실패했다(업로드가 중간에 끊김). 읽을 수 없는 uri(보낸 앱이 권한을 안 줌)는 빼고 개수를 알린다.
    private var pendingShare: Intent? = null
    private var channel: MethodChannel? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        if (isShare(intent)) pendingShare = intent
        super.onCreate(savedInstanceState)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        if (isShare(intent)) {
            pendingShare = intent
            channel?.invokeMethod("shareArrived", null)
        }
    }

    private fun isShare(intent: Intent?) =
        intent?.action == Intent.ACTION_SEND || intent?.action == Intent.ACTION_SEND_MULTIPLE

    @Suppress("DEPRECATION")
    private fun sharedUris(intent: Intent): List<Uri> =
        if (intent.action == Intent.ACTION_SEND) {
            listOfNotNull(
                if (Build.VERSION.SDK_INT >= 33) intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)
                else intent.getParcelableExtra(Intent.EXTRA_STREAM)
            )
        } else {
            (if (Build.VERSION.SDK_INT >= 33) intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java)
            else intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM)) ?: emptyList()
        }

    /** 받은 공유를 꺼내 캐시에 복사한다(뒤 스레드). 결과: {files:[{path,name,mime,size}], dropped, text} */
    private fun takeShared(result: MethodChannel.Result) {
        val share = pendingShare
        pendingShare = null
        if (share == null) {
            result.success(mapOf("files" to emptyList<Any>(), "dropped" to 0, "text" to false))
            return
        }
        val uris = sharedUris(share)
        val hasText = uris.isEmpty() && share.getStringExtra(Intent.EXTRA_TEXT) != null
        thread {
            val root = File(cacheDir, "shared").apply { mkdirs() }
            // 하루 지난 복사본은 지운다(보내고 나면 쓸 일이 없다)
            root.listFiles()?.filter { System.currentTimeMillis() - it.lastModified() > 24 * 3600_000L }
                ?.forEach { it.deleteRecursively() }
            val files = uris.mapNotNull { copyShared(it, share.type, root) }
            runOnUiThread {
                result.success(mapOf("files" to files, "dropped" to uris.size - files.size, "text" to hasText))
            }
        }
    }

    private fun copyShared(uri: Uri, fallbackMime: String?, root: File): Map<String, Any?>? = try {
        var name: String? = null
        contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { c ->
            if (c.moveToFirst()) name = c.getString(0)
        }
        val displayName = (name ?: uri.lastPathSegment ?: "shared")
            .replace(Regex("[\\\\/:*?\"<>|]"), "_").ifBlank { "shared" }
        val dir = File(root, System.nanoTime().toString()).apply { mkdirs() }
        val target = File(dir, displayName)
        contentResolver.openInputStream(uri)!!.use { input -> target.outputStream().use { input.copyTo(it) } }
        val mime = contentResolver.getType(uri)?.takeIf { it != "*/*" } ?: fallbackMime?.takeIf { !it.contains('*') }
        mapOf("path" to target.path, "name" to displayName, "mime" to mime, "size" to target.length())
    } catch (e: Exception) {
        null
    }

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        val ch = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "beemate/media")
        channel = ch
        ch.setMethodCallHandler { call, result ->
            when (call.method) {
                "takeShared" -> takeShared(result)
                "save" -> {
                    val path = call.argument<String>("path")!!
                    val name = call.argument<String>("name")!!
                    val mime = call.argument<String>("mime") ?: "application/octet-stream"
                    // 큰 동영상 복사가 UI 스레드를 막지 않게
                    thread {
                        try {
                            val uri = save(path, name, mime)
                            runOnUiThread { result.success(uri) }
                        } catch (e: Exception) {
                            runOnUiThread { result.error("save", e.message, null) }
                        }
                    }
                }
                "open" -> {
                    val uri = Uri.parse(call.argument<String>("uri")!!)
                    val mime = call.argument<String>("mime")
                    try {
                        startActivity(
                            Intent(Intent.ACTION_VIEW).setDataAndType(uri, mime)
                                .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                        )
                        result.success(true)
                    } catch (e: ActivityNotFoundException) {
                        result.success(false)
                    }
                }
                else -> result.notImplemented()
            }
        }
    }

    private fun save(path: String, name: String, mime: String): String {
        val source = File(path)
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
            val dir = File(getExternalFilesDir(null), "BeeMate").apply { mkdirs() }
            val target = File(dir, name)
            source.copyTo(target, overwrite = true)
            return Uri.fromFile(target).toString()
        }
        val volume = MediaStore.VOLUME_EXTERNAL_PRIMARY
        val (collection, dir) = when {
            mime.startsWith("image/") -> MediaStore.Images.Media.getContentUri(volume) to "${Environment.DIRECTORY_PICTURES}/BeeMate"
            mime.startsWith("video/") -> MediaStore.Video.Media.getContentUri(volume) to "${Environment.DIRECTORY_MOVIES}/BeeMate"
            else -> MediaStore.Downloads.getContentUri(volume) to "${Environment.DIRECTORY_DOWNLOADS}/BeeMate"
        }
        val values = ContentValues().apply {
            put(MediaStore.MediaColumns.DISPLAY_NAME, name)
            put(MediaStore.MediaColumns.MIME_TYPE, mime)
            put(MediaStore.MediaColumns.RELATIVE_PATH, dir)
            put(MediaStore.MediaColumns.IS_PENDING, 1)
        }
        val uri = contentResolver.insert(collection, values) ?: throw IOException("저장소에 항목을 만들지 못했다")
        try {
            contentResolver.openOutputStream(uri)!!.use { out -> source.inputStream().use { it.copyTo(out) } }
            values.clear()
            values.put(MediaStore.MediaColumns.IS_PENDING, 0)
            contentResolver.update(uri, values, null, null)
        } catch (e: Exception) {
            contentResolver.delete(uri, null, null)
            throw e
        }
        return uri.toString()
    }
}
