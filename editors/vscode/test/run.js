// Runs inside VS Code: opens a migration of a small project and does what a
// person would do. Start it with test/run.sh.
const assert = require('assert')
const fs = require('fs')
const path = require('path')
const vscode = require('vscode')

async function until (what, get) {
  for (let i = 0; i < 150; i++) {
    const got = await get()
    if (got) return got
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error('waited in vain for ' + what)
}

exports.run = async () => {
  const root = vscode.workspace.workspaceFolders[0].uri.fsPath
  const log = []
  try {
    const uri = vscode.Uri.file(path.join(root, 'db', '00002_index.sql'))
    const doc = await vscode.workspace.openTextDocument(uri)
    await vscode.window.showTextDocument(doc)
    const codes = u => vscode.languages.getDiagnostics(u).filter(d => d.source === 'stablgo').map(d => d.code.value ?? d.code)
    await until('a finding', () => codes(uri).includes('lock.index-not-concurrent'))
    log.push('findings: ' + codes(uri).join(' '))
    const at = new vscode.Position(1, 5)
    const hover = await until('a hover', async () => (await vscode.commands.executeCommand('vscode.executeHoverProvider', uri, at))[0])
    log.push('hover: ' + hover.contents[0].value.split('\n')[1])
    const all = new vscode.Range(0, 0, doc.lineCount, 0)
    const hints = await vscode.commands.executeCommand('vscode.executeInlayHintProvider', uri, all)
    log.push('inlay: ' + hints.map(h => h.label).join(', '))
    const actions = await vscode.commands.executeCommand('vscode.executeCodeActionProvider', uri, new vscode.Range(1, 0, 1, 5), undefined, 20)
    log.push('actions: ' + actions.map(a => a.title).join(' | '))
    assert(actions.some(a => a.title.startsWith('Make it safe: Index')), 'no fix')
    // Through the menu's own command, as the edit takes another way otherwise.
    vscode.window.activeTextEditor.selection = new vscode.Selection(at, at)
    await vscode.commands.executeCommand('editor.action.codeAction', { kind: 'quickfix', apply: 'first', preferred: true })
    await until('the fix', () => !doc.getText().includes('CREATE INDEX'))
    await doc.save() // only this one, as a person might
    const made = fs.readFileSync(path.join(root, 'db', '00003_index_index.sql'), 'utf8')
    assert(made.includes('CREATE INDEX CONCURRENTLY orders_total'), 'the new migration is not on disk: ' + made)
    log.push('files: ' + fs.readdirSync(path.join(root, 'db')).join(' '))
    for (const f of fs.readdirSync(path.join(root, 'db'))) log.push('--- ' + f, fs.readFileSync(path.join(root, 'db', f), 'utf8').trimEnd())
    await until('no finding after the fix', () => !codes(uri).includes('lock.index-not-concurrent'))
    const draft = await vscode.workspace.openTextDocument({ language: 'sql', content: 'DROP TABLE orders;' })
    await until('a finding in a draft', () => codes(draft.uri).includes('data.drop-table'))
    await vscode.commands.executeCommand('stablgo.restart')
    await until('a finding after the restart', () => codes(draft.uri).includes('data.drop-table'))
    log.push('OK')
  } catch (e) {
    log.push('FAILED ' + e.stack)
    throw e
  } finally {
    fs.writeFileSync(path.join(root, 'result.txt'), log.join('\n') + '\n')
  }
}
