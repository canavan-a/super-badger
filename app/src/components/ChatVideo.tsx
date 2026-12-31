import React, {useState} from 'react';
import {ActivityIndicator, StyleSheet, Text, View} from 'react-native';
import Video from 'react-native-video';

import {SANS} from '../fonts';
import {mediaURL} from '../api';
import {Theme} from '../theme';

// The widest a video shows inline in a bubble; tall (portrait) ones are
// capped too, like ChatImage.
const MAX_WIDTH = 280;
const MAX_HEIGHT = 360;

// One video in the transcript (a tool's show_video, or one opencode's video
// tool made — see chat.ts's video Part). Streamed from the server's /media
// (which answers Range requests, so it seeks without downloading it all)
// and played inline with sound, with the player's own controls (play,
// seek, fullscreen). It never plays by itself. ChatVideo.web.tsx is the
// browser's.
export const ChatVideo = React.memo(function ChatVideo({
  url,
  name,
  theme,
}: {
  url: string;
  name?: string;
  theme: Theme;
}): React.JSX.Element {
  const uri = mediaURL(url);
  const [aspect, setAspect] = useState<number | null>(null);
  const [failed, setFailed] = useState(false);

  if (failed) {
    return (
      <Text style={[styles.failed, {color: theme.textMuted, backgroundColor: theme.surfaceAlt}]}>
        🎬 {name || 'Video'} couldn't be played
      </Text>
    );
  }

  // 16:9 until the video's own size is known.
  const ratio = aspect ?? 16 / 9;
  let width = MAX_WIDTH;
  let height = width / ratio;
  if (height > MAX_HEIGHT) {
    height = MAX_HEIGHT;
    width = height * ratio;
  }

  return (
    <View
      accessibilityLabel={name ? `Video ${name}` : 'Video'}
      style={[styles.frame, {width, height, borderColor: theme.border}]}>
      <Video
        source={{uri}}
        style={styles.fill}
        controls
        paused
        resizeMode="contain"
        playInBackground={false}
        onLoad={d => {
          const {width: w, height: h, orientation} = d.naturalSize ?? {};
          if (w && h) setAspect(orientation === 'portrait' && w > h ? h / w : w / h);
        }}
        onError={() => setFailed(true)}
      />
      {aspect === null && (
        <View style={styles.loading} pointerEvents="none">
          <ActivityIndicator color="#fff" />
        </View>
      )}
    </View>
  );
});

const styles = StyleSheet.create({
  frame: {
    borderRadius: 8,
    borderWidth: 1,
    overflow: 'hidden',
    backgroundColor: '#000',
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
