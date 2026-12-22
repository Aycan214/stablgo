// Bundles the extension and collects the licenses of what is in the bundle.
const esbuild = require('esbuild')
const fs = require('fs')
const path = require('path')

const result = esbuild.buildSync({
  entryPoints: ['extension.js'], bundle: true, platform: 'node', format: 'cjs', target: 'node20', external: ['vscode'], minify: true, metafile: true, outfile: 'dist/extension.js'
})
const packages = new Set()
for (const file of Object.keys(result.metafile.inputs)) {
  const at = file.lastIndexOf('node_modules/')
  if (at >= 0) packages.add(file.slice(0, at + 13) + file.slice(at + 13).split('/').slice(0, file[at + 13] === '@' ? 2 : 1).join('/'))
}
let out = 'This extension contains these packages.\n'
for (const dir of [...packages].sort()) {
  const { name, version } = JSON.parse(fs.readFileSync(path.join(dir, 'package.json'), 'utf8'))
  const license = fs.readdirSync(dir).find(f => /^licen[sc]e/i.test(f))
  if (!license) throw new Error(`${name} has no license file`)
  out += `\n${'='.repeat(70)}\n${name} ${version}\n\n${fs.readFileSync(path.join(dir, license), 'utf8').trim()}\n`
}
fs.writeFileSync('dist/LICENSES.txt', out)
console.log(`${packages.size} packages: ${[...packages].map(p => path.basename(p)).join(', ')}`)
