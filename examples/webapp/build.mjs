import { createRequire } from 'node:module'
import { mkdir, readFile, writeFile, copyFile } from 'node:fs/promises'

const require = createRequire(
  new URL('../../sdks/ts/package.json', import.meta.url),
)
const ts = require('typescript')
const root = new URL('./', import.meta.url)
await mkdir(new URL('dist/', root), { recursive: true })
const source = await readFile(new URL('client.ts', root), 'utf8')
const result = ts.transpileModule(source, {
  compilerOptions: {
    target: ts.ScriptTarget.ES2022,
    module: ts.ModuleKind.ES2022,
  },
})
await writeFile(new URL('dist/app.js', root), result.outputText)
for (const file of ['index.html', 'styles.css']) {
  await copyFile(new URL(file, root), new URL('dist/' + file, root))
}
