import { createRequire } from 'node:module'

const sdk = createRequire(new URL('../sdks/ts/package.json', import.meta.url))
const { default: js } = await import(sdk.resolve('@eslint/js'))
const { default: tseslint } = await import(sdk.resolve('typescript-eslint'))
const { default: prettier } = await import(
  sdk.resolve('eslint-config-prettier')
)
const { default: globals } = await import(sdk.resolve('globals'))

export default tseslint.config(
  { ignores: ['.cache/**', 'artifacts/**', 'node_modules/**'] },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  prettier,
  {
    languageOptions: { globals: globals.node },
    rules: {
      curly: ['error', 'all'],
      'max-statements-per-line': ['error', { max: 1 }],
      '@typescript-eslint/consistent-type-imports': 'error',
    },
  },
)
