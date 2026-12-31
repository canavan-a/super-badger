import React, {useState} from 'react';
import {ActivityIndicator, Image, Modal, Pressable, StyleSheet, Text, View} from 'react-native';

import {SANS} from '../fonts';
import {mediaURL} from '../api';
import {saveImage} from '../imageDownload';
import {Theme} from '../theme';
import {ImageViewer} from './ImageViewer';

// The widest an image shows inline in a bubble; tall images are capped too
// so one portrait shot can't take over the whole chat.
const MAX_WIDTH = 260;
const MAX_HEIGHT = 320;

// One image in the transcript (a user's attachment, a tool's file output, or
// one opencode's image_generate tool made — see chat.ts's image Part). Sized
// from the image's own aspect ratio once it loads; tap opens it full screen.
export const ChatImage = React.memo(function ChatImage({
  url,
  name,
  mime,
  theme,
}: {
  url: string;
  name?: string;
  mime?: string;
  theme: Theme;
}): React.JSX.Element {
  const uri = mediaURL(url);
  const [aspect, setAspect] = useState<number | null>(null);
  const [failed, setFailed] = useState(false);
  const [open, setOpen] = useState(false);

  if (failed) {
    return (
      <Text style={[styles.failed, {color: theme.textMuted, backgroundColor: theme.surfaceAlt}]}>
        🖼 {name || 'Image'} couldn't be loaded
      </Text>
    );
  }

  // Before the size is known: a square placeholder, so the bubble doesn't
  // jump from zero height to full height in one go.
  const ratio = aspect ?? 1;
  let width = MAX_WIDTH;
  let height = width / ratio;
  if (height > MAX_HEIGHT) {
    height = MAX_HEIGHT;
    width = height * ratio;
  }

  return (
    <>
      <Pressable
        onPress={() => setOpen(true)}
        accessibilityRole="imagebutton"
        accessibilityLabel={name ? `Image ${name}, open full screen` : 'Image, open full screen'}
        style={[
          styles.frame,
          {
            width,
            height,
            backgroundColor: theme.surfaceAlt,
            borderColor: theme.border,
          },
        ]}>
        <Image
          source={{uri}}
          style={styles.fill}
          resizeMode="cover"
          onLoad={e => {
            const src = (e.nativeEvent as {source?: {width?: number; height?: number}}).source;
            if (src?.width && src?.height) setAspect(src.width / src.height);
          }}
          onError={() => setFailed(true)}
        />
        {aspect === null && (
          <View style={styles.loading} pointerEvents="none">
            <ActivityIndicator color={theme.textMuted} />
          </View>
        )}
      </Pressable>
      <Modal visible={open} transparent animationType="fade" statusBarTranslucent onRequestClose={() => setOpen(false)}>
        <ImageViewer
          uri={uri}
          aspect={aspect}
          onClose={() => setOpen(false)}
          onDownload={() => saveImage(url, name, mime)}
        />
      </Modal>
    </>
  );
});

const styles = StyleSheet.create({
  frame: {
    borderRadius: 8,
    borderWidth: 1,
    overflow: 'hidden',
  },
  fill: {
    width: '100%',
    height: '100%',
  },
  loading: {
    ...StyleSheet.absoluteFillObject,
    alignItems: 'center',
    justifyContent: 'center',
  },
  failed: {
    fontFamily: SANS,
    fontSize: 12,
    alignSelf: 'flex-start',
    paddingHorizontal: 8,
    paddingVertical: 2,
    borderRadius: 4,
  },
});
