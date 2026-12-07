const { getConfig } = require('expo/config');
const { getDefaultConfig } = require('expo/metro-config');
const { withNativeWind } = require('nativewind/metro');

const config = getDefaultConfig(__dirname);
const { exp } = getConfig(__dirname, { isPublicConfig: true });
// Expo inlines this configuration into the web bundle.
config.cacheVersion = JSON.stringify([config.cacheVersion, exp.extra?.checkout]);

module.exports = withNativeWind(config, {
  input: './src/global.css',
  inlineRem: 16,
});
