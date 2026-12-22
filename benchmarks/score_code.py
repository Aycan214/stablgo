"""Share of the commands each tool could analyze: python score_code.py RESULTS"""
import glob, json, os, sys

print('%-12s %22s %22s' % ('project', 'stablgo', 'pgfence'))
for path in sorted(glob.glob(sys.argv[1] + '/*.stablgo.json')):
    ours = json.load(open(path, encoding='utf-8'))['coverage']
    theirs = json.load(open(path.replace('.stablgo.', '.pgfence.'), encoding='utf-8'))['coverage']
    cell = lambda part, all: '%5.1f %% of %d' % (100 * part / all, all)
    print('%-12s %22s %22s' % (os.path.basename(path).split('.')[0], cell(ours['analyzed'], ours['statements']), cell(theirs['analyzedStatements'], theirs['totalStatements'])))
