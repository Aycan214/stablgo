"""Alarms, unread commands and crashes on the real projects: python score_projects.py RESULTS"""
import json, os, re, sys
from tools import NAMES, OUT, alarms, findings

PROJECTS = ['calcom', 'langfuse', 'documenso', 'coder', 'lobechat', 'mattermost', 'supabase']
UNREAD = re.compile(r'(?i)syntax|parse|unparsed|unanalyz|semantic-error')
print('%-31s %8s %8s %8s  %s' % ('tool', 'seconds', 'alarms', 'unread', 'stopped in'))
for tool in NAMES:
    ms = count = unread = done = 0
    stopped = []
    for p in PROJECTS:
        base = '%s/%s/%s' % (OUT, tool, p)
        if not os.path.exists(base + '.rc'): continue
        done += 1
        keep, _, found = alarms(tool, p, False)
        _, code, err = findings(tool, p, False)
        ms += int(open(base + '.ms').read() or 0)
        count += len(keep)
        unread += sum(1 for r, _, _ in found if UNREAD.search(r))
        if tool == 'stablgo': unread += len(json.load(open(base + '.txt', encoding='utf-8'))['coverage']['unanalyzable'])
        if (not found and code not in (0, 1)) or code == 124 or re.search(r'(?i)panicked|traceback|out of memory', err or ''): stopped.append(p)
    if done: print('%-31s %8.1f %8d %8d  %s' % (NAMES[tool], ms / 1000, count, unread, ', '.join(stopped)))
