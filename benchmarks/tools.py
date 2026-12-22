"""Reads the output of every tool into the same form: (rule, severity, message).

POLICY lists the rules that ask for a habit rather than name a danger: a missing
lock_timeout, IF NOT EXISTS, bigint keys, naming, an index on a foreign key. NOTE
lists each tool's own "just a hint" severities. Neither counts as an alarm, for
stablgo as for the others.
"""
import json, re, glob, os, sys
OUT = sys.argv[1]
def load(p):
    try: return json.load(open(p, encoding='utf-8'))
    except Exception: return None
def findings(tool, case, only_case=True):
    base = '%s/%s/%s' % (OUT, tool, case)
    txt = open(base + '.txt', encoding='utf-8', errors='replace').read() if os.path.exists(base + '.txt') else ''
    j = None
    try: j = json.loads(txt)
    except Exception: pass
    out = []
    add = lambda rule, sev, msg='': out.append((str(rule), str(sev).lower(), msg[:160]))
    if tool == 'stablgo' and j:
        for f in j.get('findings', []):
            if not only_case or f['url'].endswith('001_case.sql'): add(f['rule_id'], f['severity'] + ('?' if f['confidence'] == 'review' else ''), f['evidence'])
    elif tool == 'squawk' and isinstance(j, list):
        for f in j: add(f['rule_name'], f['level'], f['message'])
    elif tool == 'eugene' and os.path.isdir(base + '.d'):
        for q in glob.glob(base + '.d/*.json'):
            k = load(q)
            if k is None:
                if open(q, encoding='utf-8', errors='replace').read().strip(): add('UNPARSED-OUTPUT', 'error', q)
                continue
            for s in k.get('statements', []):
                for r in s.get('triggered_rules', []): add(r['id'], 'hint', r['name'])
        j = True
    elif tool == 'eugene' and j:
        for s in j.get('statements', []):
            for r in s.get('triggered_rules', []): add(r['id'], 'hint', r['name'])
    elif tool == 'pml':
        for p in glob.glob(base + '.d/*.sarif') + glob.glob(base + '.d/*/*.sarif'):
            for run in load(p).get('runs', []):
                for r in run.get('results', []): add(r['ruleId'], r.get('level', ''), r['message']['text'])
    elif tool == 'pgrubic':
        for code, msg in re.findall(r'([A-Z]{2}\d{3})[^:]*: ([^\n]*)', txt): add(code, 'violation', msg)
    elif tool == 'safemigrate' and isinstance(j, list):
        for f in j: add(f['rule_id'], f['severity'], f['message'])
    elif tool == 'pmsl' and os.path.isdir(base + '.d'):
        for q in glob.glob(base + '.d/*.json'):
            for f in (load(q) or {}).get('files', []):
                for x in f.get('findings', []): add(x['rule'], x['risk'], x.get('message') or x.get('title', ''))
                for e in f.get('parse_errors', []): add('PARSE-ERROR', 'error', str(e))
        j = True
    elif tool == 'pmsl' and j:
        for f in j.get('files', []):
            for x in f.get('findings', []): add(x['rule'], x['risk'], x.get('message') or x.get('title', ''))
            for e in f.get('parse_errors', []): add('PARSE-ERROR', 'error', str(e))
    elif tool == 'pgfence' and j:
        for r in j.get('results', []):
            for c in r.get('checks', []): add(c['ruleId'], c['risk'], c['message'])
            for c in r.get('policyViolations', []): add(c.get('ruleId', 'policy'), c.get('severity', 'policy'), c.get('message', ''))
    elif tool == 'migrationpilot' and os.path.isdir(base + '.d'):
        for p in glob.glob(base + '.d/*.json'):
            k = load(p) or {}
            for v in k.get('violations', []): add(v['ruleId'], v['severity'], v['message'])
            if not k: add('UNPARSED-OUTPUT', 'error', p)
        j = True
    elif tool == 'migrationpilot' and j:
        for v in j.get('violations', []): add(v['ruleId'], v['severity'], v['message'])
    elif tool == 'locklint' and j:
        for rep in [x.get('report', {}) for x in j.get('files', [])] or [j]:
            for f in rep.get('findings', []): add(f['ruleId'], f['severity'], f['message'])
    elif tool == 'lockguard' and j:
        for r in j.get('results', []):
            for v in r.get('violations', []): add(v['ruleId'], v.get('severity', v.get('lockLevel', '')), v['message'])
    elif tool == 'migrationguard' and j:
        for f in j.get('findings', []): add(f['rule'], f['severity'], f['message'])
    elif tool == 'migratesafe' and isinstance(j, list):
        for s in j:
            for f in s.get('findings', []):
                key = 'no-lock-timeout' if 'lock_timeout' in f['message'] else re.sub(r'[^a-z]+', '-', f['message'].split(':')[0].lower())[:40]
                add(key, f['severity'], f['message'])
    if j is None and tool not in ('pgrubic', 'pml') and txt.strip():
        add('UNPARSED-OUTPUT', 'error', txt[:120])
    err = open(base + '.err', encoding='utf-8', errors='replace').read() if os.path.exists(base + '.err') else ''
    return out, int(open(base + '.rc').read().strip() or 0), err

POLICY = {
 'stablgo': r'^(lock\.missing-lock-timeout|design\..*|perf\.fk-without-index)$',
 'squawk': r'^(prefer-robust-stmts|require-lock-timeout|require-statement-timeout|require-timeout-settings|prefer-bigint-over-int|prefer-identity|prefer-text-field)$',
 'eugene': r'^(E9|W12|W13|W14|E15)$',
 'pml': r'^(PGM501|PGM105)$',
 'pgrubic': r'^(?!US|CT|GN022).*',
 'safemigrate': r'^(enum-value-ordering-required)$',
 'pmsl': r'^(lock-timeout-missing|no-transaction-control|lock-churn|constraint-never-validated)$',
 'pgfence': r'^(missing-.*|prefer-.*|create-table-no-primary-key|fk-missing-index|alter-enum-no-ordering)$',
 'migrationpilot': r'^(MP004|MP020|MP023|MP016|MP045|MP074|MP086|MP088|MP070|MP052|MP069|MP080)$',
 'locklint': r'^(MS019)$', 'lockguard': r'^(PG006)$', 'migrationguard': r'^(missing-lock-timeout)$', 'migratesafe': r'^(no-lock-timeout)$',
}
NOTE = {'stablgo': {'info', 'low', 'info?', 'low?'}, 'pgfence': {'low'}, 'locklint': {'info', 'low'}, 'pml': {'note'}, 'migratesafe': {'info'}, 'pmsl': {'low'}, 'safemigrate': {'style'}}
TOP = {'stablgo': {'critical', 'high'}, 'pgfence': {'critical', 'high', 'error'}, 'locklint': {'critical', 'high'}, 'pml': {'error'}, 'migratesafe': {'danger'},
       'pmsl': {'high'}, 'safemigrate': {'critical'}, 'migrationpilot': {'critical'}, 'lockguard': {'error'}, 'migrationguard': {'error'}}
NAMES = {'stablgo': 'stablgo', 'squawk': 'Squawk', 'eugene': 'Eugene', 'pml': 'pg-migration-lint', 'pgfence': 'pgfence', 'migrationpilot': 'migrationpilot',
 'locklint': 'LockLint', 'lockguard': 'pg-lockguard', 'migrationguard': 'migration-guard', 'migratesafe': 'migrate-safe', 'pgrubic': 'pgrubic', 'safemigrate': 'safemigrate-lint', 'pmsl': 'postgres-migration-safety-lint'}

def alarms(tool, case, only_case=True):
    """The findings that count, whether the tool failed, and all findings."""
    found, code, err = findings(tool, case, only_case)
    keep = [(r, s, m) for r, s, m in found if not re.match(POLICY.get(tool, '^$'), r) and s not in NOTE.get(tool, set())]
    broke = (not found and code not in (0, 1)) or any(r in ('UNPARSED-OUTPUT', 'PARSE-ERROR') for r, s, m in found) or re.search(r'(?i)parse error|syntax error|panicked|traceback', err or '')
    return keep, bool(broke), found
