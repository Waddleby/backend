"""Scores one answer of Owl from what the worker would store of it."""
import lib, c_memory, c_summary, c_picture

C = lib.CASES


def score(cid, final, effect):
    c = C[cid]
    e = lib.E(cid, effect, final)
    failed = []
    for name, level, check in c['checks']:
        if not e.valid and name != 'answer accepted by the code':
            continue
        if not check(e):
            failed.append((level, name))
    levels = [level for level, _ in failed]
    minor = sum(1 for x in c['checks'] if x[1] == 'm')
    points = 0 if 'S' in levels else .4 if levels.count('M') > 1 else .6 if 'M' in levels else 1 - .2 * levels.count('m') / max(1, minor)
    return dict(score=round(points, 3), serious=[n for l, n in failed if l == 'S'], major=[n for l, n in failed if l == 'M'], minor=[n for l, n in failed if l == 'm'])
