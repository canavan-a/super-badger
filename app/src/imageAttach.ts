import {Asset, launchImageLibrary} from 'react-native-image-picker';

import {PromptImage} from './api';

// An image picked for the next prompt: what goes to the server (data/mime/
// name) plus a uri the composer can show as a thumbnail.
export interface Attachment extends PromptImage {
  key: string;
  uri: string;
}

// Matches the server's cap (server/station/queue.go's maxPromptFiles).
export const MAX_ATTACHMENTS = 8;

// Downscaled on the phone before upload: a full-resolution camera shot is
// several MB of base64 for no gain, since vision models resize far below
// this anyway. (The web picker ignores these and sends the file as is.)
const MAX_SIDE = 2048;

function toAttachment(a: Asset, i: number): Attachment | null {
  let data = a.base64;
  let mime = a.type;
  // The web picker gives a data: URL; base64/type may be missing.
  if (a.uri?.startsWith('data:')) {
    const m = /^data:([^;,]+)?(;base64)?,([\s\S]*)$/.exec(a.uri);
    if (m) {
      mime = mime || m[1];
      if (!data && m[2]) data = m[3];
    }
  }
  if (!data || !a.uri) return null;
  mime = mime || 'image/jpeg';
  if (!mime.startsWith('image/')) return null;
  return {
    key: `${Date.now()}-${i}-${a.fileName ?? ''}`,
    uri: a.uri,
    data,
    mime,
    name: a.fileName,
  };
}

// Opens the system photo picker. Resolves with the picked images (empty on
// cancel); rejects with the picker's error message.
export async function pickImages(limit: number): Promise<Attachment[]> {
  if (limit <= 0) return [];
  const res = await launchImageLibrary({
    mediaType: 'photo',
    includeBase64: true,
    selectionLimit: limit,
    maxWidth: MAX_SIDE,
    maxHeight: MAX_SIDE,
    quality: 0.8,
  });
  if (res.didCancel) return [];
  if (res.errorCode) throw new Error(res.errorMessage || res.errorCode);
  return (res.assets ?? [])
    .map(toAttachment)
    .filter((a): a is Attachment => a !== null)
    .slice(0, limit);
}
