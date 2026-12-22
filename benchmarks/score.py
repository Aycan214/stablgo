"""Scores the labelled test: python score.py RESULTS CASES_JSON [-v]"""
import collections, json, os, sys
from tools import NAMES, OUT, TOP, alarms

meta = json.load(open(sys.argv[2]))
rows = {}
for tool in NAMES:
    if not os.path.isdir(os.path.join(OUT, tool)): continue
    r = collections.Counter(); miss, fp, broken, top = [], [], [], 0
    for m in meta:
        keep, broke, allf = alarms(tool, m['id'])
        if broke: broken.append(m['id'])
        if m['label'] == 'unsafe':
            if keep:
                r['tp'] += 1
                top += any(s in TOP.get(tool, {s}) for _, s, _ in keep)
            else: miss.append(m['id'])
        elif m['label'] == 'safe':
            if keep: fp.append(m['id'] + ' (' + ', '.join(sorted({x[0] for x in keep})) + ')')
    rows[tool] = dict(tp=r['tp'], top=top, miss=miss, fp=fp, broken=broken)
nu = sum(m['label'] == 'unsafe' for m in meta); ns = sum(m['label'] == 'safe' for m in meta)
print('%-31s %8s %8s %8s %6s %6s' % ('tool', 'caught', 'at top', 'quiet', 'F1', 'errors'))
for tool, x in sorted(rows.items(), key=lambda kv: -(2 * kv[1]['tp'] / (2 * kv[1]['tp'] + len(kv[1]['fp']) + len(kv[1]['miss'])))):
    f1 = 2 * x['tp'] / (2 * x['tp'] + len(x['fp']) + len(x['miss']))
    print('%-31s %4d/%-3d %4d/%-3d %4d/%-3d %6.2f %6d' % (NAMES[tool], x['tp'], nu, x['top'], nu, ns - len(x['fp']), ns, f1, len(x['broken'])))
if '-v' in sys.argv:
    for tool, x in rows.items():
        print('\n##', NAMES[tool]); print('  missed:', ' '.join(x['miss'])); print('  false alarms:', ' | '.join(x['fp'])); print('  errors:', ' '.join(x['broken']))
