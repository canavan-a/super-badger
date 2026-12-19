import React, {useState} from 'react';
import {StyleSheet, Text} from 'react-native';

import {mediaURL} from '../api';
import {Theme} from '../theme';

const MAX_WIDTH = 280;
const MAX_HEIGHT = 360;

// The browser's ChatVideo (see ChatVideo.tsx): a plain <video> with the
// browser's controls, sound on, sized to the video once its metadata loads.
export const ChatVideo = React.memo(function ChatVideo({
  url,
  name,
  theme,
}: {
  url: string;
  name?: string;
  theme: Theme;
}): React.JSX.Element {
  const [failed, setFailed] = useState(false);
  if (failed) {
    return (
      <Text style={[styles.failed, {color: theme.textMuted, backgroundColor: theme.surfaceAlt}]}>
        🎬 {name || 'Video'} couldn't be played
      </Text>
    );
  }
  return React.createElement('video', {
    src: mediaURL(url),
    controls: true,
    preload: 'metadata',
    playsInline: true,
    title: name,
    onError: () => setFailed(true),
    style: {
      display: 'block',
      maxWidth: MAX_WIDTH,
      maxHeight: MAX_HEIGHT,
      width: '100%',
      borderRadius: 8,
      border: `1px solid ${theme.border}`,
      background: '#000',
    },
  });
});

const styles = StyleSheet.create({
  failed: {
    fontSize: 12,
    alignSelf: 'flex-start',
    paddingHorizontal: 8,
    paddingVertical: 2,
    borderRadius: 4,
  },
});
