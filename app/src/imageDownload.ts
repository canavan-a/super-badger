// Saving a chat image to the device. On the web the browser downloads it
// (fetched first, so the saved file gets a proper name even though /media
// URLs carry none). On Android the native ImageSaver module (see
// android/.../ImageSaverModule.kt) has the system DownloadManager put it in
// Pictures/Super Galleon, where the gallery finds it.
import {NativeModules, PermissionsAndroid, Platform} from 'react-native';

import {mediaURL} from './api';

const EXT: Record<string, string> = {
  'image/png': 'png',
  'image/jpeg': 'jpg',
  'image/jpg': 'jpg',
  'image/gif': 'gif',
  'image/webp': 'webp',
  'image/svg+xml': 'svg',
  'image/bmp': 'bmp',
  'image/avif': 'avif',
  'image/heic': 'heic',
};

// A safe file name for the image: its own name when it has one, else a
// timestamped one, with an extension matching its type.
export function imageFileName(name: string | undefined, mime: string | undefined, now = new Date()): string {
  let base = (name ?? '').split(/[\\/]/).pop() ?? '';
  base = base.replace(/[^\w.\- ]+/g, '_').trim();
  if (!base || base === '.' || base === '..') {
    const pad = (n: number) => String(n).padStart(2, '0');
    base =
      `image-${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}` +
      `-${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`;
  }
  if (!/\.[A-Za-z0-9]{2,5}$/.test(base)) {
    base += `.${EXT[(mime ?? '').toLowerCase()] ?? 'png'}`;
  }
  return base;
}

interface ImageSaverNative {
  save(url: string, fileName: string, mime: string): Promise<void>;
}

// Saves the image at url (a server-relative /media path, as image parts
// carry). Resolves once it's saved; rejects with a readable message.
export async function saveImage(url: string, name?: string, mime?: string): Promise<void> {
  const fileName = imageFileName(name, mime);
  const src = mediaURL(url);

  if (Platform.OS === 'web') {
    const res = await fetch(src);
    if (!res.ok) throw new Error(`Download failed (${res.status})`);
    const blob = await res.blob();
    const objectURL = URL.createObjectURL(blob);
    try {
      const a = document.createElement('a');
      a.href = objectURL;
      a.download = fileName;
      document.body.appendChild(a);
      a.click();
      a.remove();
    } finally {
      // Give the browser a moment to start the download before revoking.
      setTimeout(() => URL.revokeObjectURL(objectURL), 10_000);
    }
    return;
  }

  const saver = NativeModules.ImageSaver as ImageSaverNative | undefined;
  if (!saver) throw new Error('Saving images needs the updated app (rebuild it)');
  if (src.startsWith('data:')) throw new Error("This image isn't on the server yet");
  if (Platform.OS === 'android' && Number(Platform.Version) < 29) {
    const granted = await PermissionsAndroid.request(PermissionsAndroid.PERMISSIONS.WRITE_EXTERNAL_STORAGE);
    if (granted !== PermissionsAndroid.RESULTS.GRANTED) throw new Error('Storage permission denied');
  }
  await saver.save(src, fileName, mime ?? '');
}
