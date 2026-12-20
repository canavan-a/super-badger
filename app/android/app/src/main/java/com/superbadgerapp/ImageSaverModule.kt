package com.superbadgerapp

import android.app.DownloadManager
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.net.Uri
import android.os.Build
import android.os.Environment
import com.facebook.react.ReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod
import com.facebook.react.uimanager.ViewManager

// Saves a chat image to the phone: the system DownloadManager fetches it
// from the server's /media URL into Pictures/Super Galleon, where the
// gallery picks it up, and shows its own "download complete" notification.
// Android 10+ needs no permission for this; on older versions the JS side
// asks for WRITE_EXTERNAL_STORAGE first (see src/imageDownload.ts).
class ImageSaverModule(private val reactCtx: ReactApplicationContext) :
    ReactContextBaseJavaModule(reactCtx) {

  override fun getName() = "ImageSaver"

  private val dm: DownloadManager
    get() = reactCtx.getSystemService(Context.DOWNLOAD_SERVICE) as DownloadManager

  @ReactMethod
  fun save(url: String, fileName: String, mime: String, promise: Promise) {
    try {
      val req =
          DownloadManager.Request(Uri.parse(url))
              .setTitle(fileName)
              .setDescription("Saving image")
              .setNotificationVisibility(
                  DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED)
              .setDestinationInExternalPublicDir(
                  Environment.DIRECTORY_PICTURES, "Super Galleon/$fileName")
      if (mime.isNotEmpty()) req.setMimeType(mime)
      if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
        @Suppress("DEPRECATION") req.allowScanningByMediaScanner()
      }
      val id = dm.enqueue(req)

      val receiver =
          object : BroadcastReceiver() {
            override fun onReceive(c: Context, i: Intent) {
              if (i.getLongExtra(DownloadManager.EXTRA_DOWNLOAD_ID, -1) != id) return
              try {
                reactCtx.unregisterReceiver(this)
              } catch (_: Exception) {}
              dm.query(DownloadManager.Query().setFilterById(id)).use { cur ->
                if (cur == null || !cur.moveToFirst()) {
                  promise.reject("save_failed", "download row missing")
                  return
                }
                val status = cur.getInt(cur.getColumnIndexOrThrow(DownloadManager.COLUMN_STATUS))
                if (status == DownloadManager.STATUS_SUCCESSFUL) {
                  promise.resolve(null)
                } else {
                  val reason = cur.getInt(cur.getColumnIndexOrThrow(DownloadManager.COLUMN_REASON))
                  promise.reject("save_failed", "status=$status reason=$reason")
                }
              }
            }
          }
      val filter = IntentFilter(DownloadManager.ACTION_DOWNLOAD_COMPLETE)
      if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
        reactCtx.registerReceiver(receiver, filter, Context.RECEIVER_EXPORTED)
      } else {
        @Suppress("UnspecifiedRegisterReceiverFlag") reactCtx.registerReceiver(receiver, filter)
      }
    } catch (e: Exception) {
      promise.reject("save_failed", e)
    }
  }
}

class ImageSaverPackage : ReactPackage {
  override fun createNativeModules(reactContext: ReactApplicationContext): List<NativeModule> =
      listOf(ImageSaverModule(reactContext))

  override fun createViewManagers(reactContext: ReactApplicationContext): List<ViewManager<*, *>> =
      emptyList()
}
