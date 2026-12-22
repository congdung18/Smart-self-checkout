const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const { parseEnv } = require('node:util');

module.exports = ({ config }) => {
  let rootEnv = {};
  try {
    rootEnv = parseEnv(readFileSync(resolve(__dirname, '../.env'), 'utf8'));
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }

  const value = (key) => process.env[key] ?? rootEnv[key];
  return {
    ...config,
    extra: {
      ...config.extra,
      checkout: {
        api: value('EXPO_PUBLIC_API_URL'),
        store: value('EXPO_PUBLIC_STORE_ID'),
        bankSchemes: value('EXPO_PUBLIC_BANK_SCHEMES'),
        exitSimulator: value('EXPO_PUBLIC_ENABLE_EXIT_SIMULATOR') === 'true',
        demo: value('EXPO_PUBLIC_DEMO_PAYMENT') === 'true',
      },
    },
  };
};
