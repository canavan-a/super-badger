// AsyncStorage is a native module; under Jest it needs the official in-memory
// mock, or anything that imports src/settings.ts fails with "AsyncStorage is null".
jest.mock('@react-native-async-storage/async-storage', () =>
  require('@react-native-async-storage/async-storage/jest/async-storage-mock'),
);

// react-native-image-picker ships untranspiled TypeScript (which the preset
// doesn't transform in node_modules) around a native module; the picker never
// opens under Jest anyway.
jest.mock('react-native-image-picker', () => ({
  launchImageLibrary: jest.fn(async () => ({didCancel: true})),
  launchCamera: jest.fn(async () => ({didCancel: true})),
}));
