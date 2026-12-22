"""Compares the tools with what PostgreSQL measured: score.py RESULTS TRUTH_FOLDER PROJECT... [-v TOOL]

A file counts as caught when the tool gives at least one alarm in it. What counts
as an alarm is the same as in the labelled test (tools.py).
"""
import collections, glob, json, os, re, sys
from tools import NAMES, NOTE, OUT, POLICY, load

def rel(path, project):
    path = path.replace('\\', '/'); mark = f'real/{project}/'; i = path.find(mark)
    return (path[i + len(mark):] if i >= 0 else path.removeprefix('./')).replace('@', '/')  # see projects.sh
def files_of(tool, p):
    """{file: rules}, or None if the tool gave nothing for the project."""
    base, out = f'{OUT}/{tool}/{p}', collections.defaultdict(set)
    if not os.path.exists(base + '.rc'): return None
    def add(path, rule, sev):
        if not re.match(POLICY.get(tool, '^$'), str(rule)) and str(sev).lower() not in NOTE.get(tool, set()): out[rel(path, p)].add(str(rule))
    text = open(base + '.txt', encoding='utf-8', errors='replace').read()
    try: j = json.loads(text)
    except Exception: j = None
    if tool == 'pgrubic':
        plain = re.sub(r'\x1b\]8;;[^\x1b\n]*|\x1b\[[\d;]*m', '', text)
        for path, code in re.findall(r'(?m)^(\S+\.sql):\d+:\d+:\s*([A-Z]{2}\d{3})', plain): add(path, code, '')
        return out
    if tool == 'pml':
        for q in glob.glob(base + '.d/**/*.sarif', recursive=True):
            for run in (load(q) or {}).get('runs', []):
                for r in run.get('results', []): add(r['locations'][0]['physicalLocation']['artifactLocation']['uri'], r['ruleId'], r.get('level', ''))
        return out
    if tool in ('eugene', 'migrationpilot'):
        for q in glob.glob(base + '.d/*.json'):
            k = load(q) or {}
            for s in k.get('statements', []) if tool == 'eugene' else []:
                for r in s.get('triggered_rules', []): add(k['name'], r['id'], 'hint')
            for v in k.get('violations', []) if tool == 'migrationpilot' else []: add(k['file'], v['ruleId'], v['severity'])
        return out
    if j is None: return None
    if tool == 'stablgo':
        for f in j['findings']: add(f['url'], f['rule_id'], f['severity'] + ('?' if f['confidence'] == 'review' else ''))
    elif tool == 'squawk':
        for f in j: add(f['file'], f['rule_name'], f['level'])
    elif tool == 'pgfence':
        for r in j.get('results', []):
            for c in r.get('checks', []): add(r['filePath'], c['ruleId'], c['risk'])
    elif tool == 'locklint':
        for x in j.get('files', []):
            for f in x['report'].get('findings', []): add(x['file'], f['ruleId'], f['severity'])
    elif tool == 'migrationguard':
        for f in j.get('findings', []): add(f['file'], f['rule'], f['severity'])
    elif tool == 'lockguard':
        for r in j.get('results', []):
            for v in r.get('violations', []): add(r.get('filePath') or r.get('file'), v['ruleId'], v.get('severity', v.get('lockLevel', '')))
    elif tool == 'safemigrate':
        for f in j: add(f.get('file') or f.get('path') or f.get('file_path'), f['rule_id'], f['severity'])
    elif tool == 'pmsl':
        for f in j.get('files', []):
            for x in f.get('findings', []): add(f.get('path') or f.get('file'), x['rule'], x['risk'])
    elif tool == 'migratesafe':
        for s in j:
            for f in s.get('findings', []): add(s.get('file') or s.get('path'), 'no-lock-timeout' if 'lock_timeout' in f['message'] else f['message'].split(':')[0][:40], f['severity'])
    return out

if __name__ == '__main__':
    args = sys.argv[2:]; verbose = args.pop() if '-v' in args else None
    truth_dir, projects = args[0], [a for a in args[1:] if a != '-v']
    truth = {(p, r['file']): r for p in projects for r in json.load(open(f'{truth_dir}/{p}.json', encoding='utf-8'))}
    count = collections.Counter(r['label'] for r in truth.values())
    print(len(truth), 'migrations:', dict(count))
    lines = []
    for tool in NAMES:
        got = {p: files_of(tool, p) for p in projects}; none = [p for p in projects if got[p] is None]
        if len(none) == len(projects): continue
        c, wrong = collections.Counter(), []
        for (p, f), r in truth.items():
            if r['label'] == 'unclear': continue
            rules = (got[p] or {}).get(f)
            c[r['label'], bool(rules)] += 1
            if bool(rules) != (r['label'] == 'dangerous'): wrong.append((r['label'], p, f, sorted(rules or []), r['reasons'][:3]))
        tp, fn, fp, tn = c['dangerous', True], c['dangerous', False], c['safe', True], c['safe', False]
        lines.append((2 * tp / max(1, 2 * tp + fp + fn), f'{NAMES[tool]:31} caught {tp:4}/{tp + fn:<4} {tp / max(1, tp + fn):6.1%}   quiet {tn:4}/{tn + fp:<4} {tn / max(1, tn + fp):6.1%}   F1 {2 * tp / max(1, 2 * tp + fp + fn):.3f}  {"nothing for " + ", ".join(none) if none else ""}'))
        if tool == verbose:
            for w in sorted(wrong): print('  ', *w)
    for _, l in sorted(lines, reverse=True): print(l)
