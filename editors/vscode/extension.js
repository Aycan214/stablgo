// Starts `stablgo lsp` and connects it to VS Code. Everything else happens in
// the program, so every editor gets the same answers.
const vscode = require('vscode')
const { LanguageClient, State } = require('vscode-languageclient/node')

const releases = 'https://github.com/Aycan214/stablgo#try-it'
let client

function settings () {
  const c = vscode.workspace.getConfiguration('stablgo')
  return { base: c.get('base'), pgVersion: c.get('pgVersion'), lang: c.get('lang') }
}

// A fix can need a second migration. The protocol creates it empty and types the
// text into it, which stays unsaved: whoever saves only the first file would
// have an empty migration on disk. So the file is created with its text.
async function withContents (action) {
  if (!action?.edit) return action
  const edit = new vscode.WorkspaceEdit()
  for (const [uri, edits] of action.edit.entries()) {
    const exists = await vscode.workspace.fs.stat(uri).then(() => true, () => false)
    if (exists || uri.scheme !== 'file') edit.set(uri, edits)
    else edit.createFile(uri, { contents: new TextEncoder().encode(edits.map(e => e.newText).join('')) })
  }
  action.edit = edit
  return action
}

async function start () {
  const command = vscode.workspace.getConfiguration('stablgo').get('path') || 'stablgo'
  const folder = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath
  client = new LanguageClient('stablgo', 'stablgo', { command, args: ['lsp'], options: { cwd: folder } }, {
    documentSelector: [
      ...['file', 'untitled'].flatMap(scheme => [{ scheme, language: 'sql' }, { scheme, language: 'postgres' }]),
      // The program knows which of these are migrations.
      ...['typescript', 'javascript'].map(language => ({ scheme: 'file', language, pattern: '**/*[mM]igrat*/**' }))
    ],
    initializationOptions: settings(),
    middleware: { resolveCodeAction: async (item, token, next) => withContents(await next(item, token)) }
  })
  try {
    await client.start()
  } catch (error) {
    client = undefined
    const missing = String(error).includes('ENOENT')
    const answer = await vscode.window.showErrorMessage(missing
      ? `stablgo: "${command}" was not found. Install it, or set stablgo.path.`
      : `stablgo didn't start: ${error}`, 'How to install')
    if (answer) vscode.env.openExternal(vscode.Uri.parse(releases))
  }
}

async function stop () {
  const c = client
  client = undefined
  if (c && c.state !== State.Stopped) await c.stop()
}

exports.activate = async context => {
  context.subscriptions.push(
    vscode.commands.registerCommand('stablgo.restart', async () => { await stop(); await start() }),
    vscode.workspace.onDidChangeConfiguration(async e => {
      if (e.affectsConfiguration('stablgo.path')) { await stop(); await start() } else if (e.affectsConfiguration('stablgo')) {
        await client?.sendNotification('workspace/didChangeConfiguration', { settings: { stablgo: settings() } })
      }
    })
  )
  await start()
}
exports.deactivate = stop
