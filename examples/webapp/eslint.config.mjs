import { createRequire } from 'node:module'
import base from '../../e2e/eslint.config.mjs'
const require = createRequire(
  new URL('../../sdks/ts/package.json', import.meta.url),
)
const globals = require('globals')
export default [
  ...base,
  { ignores: ['dist/**'] },
  { files: ['client.ts'], languageOptions: { globals: globals.browser } },
]
