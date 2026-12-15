#!/usr/bin/env python3
"""发布中断现场管理（tools/release.sh 的配套工具）。

为什么需要它
------------
版本号递增和 NEXT.md 归档发生在构建**之前**（二进制里要嵌版本号，无法挪到后面）。
一旦构建中途失败，仓库就停在「版本产物已递增、但没有提交/标签/Release」的半成品状态：
再跑一次发布会凭空跳一个版本号，而上次那份更新说明已经被归档掉、无法复用。

做法
----
发布开始前先把「版本产物 + NEXT.md」备份到 version/.release-in-progress/，
并记下当前 HEAD 与上一版版本号；发布成功后才删除该目录。
于是中断之后 `status` 能说清现场，`abort` 能原样退回，`--resume` 能沿用已生成的版本号继续。

用法：
  python tools/release_journal.py begin          # 发布前建现场（幂等：已存在则不覆盖）
  python tools/release_journal.py status         # 打印是否处于中断现场及可执行的退路
  python tools/release_journal.py mark-committed --version V --tag T
  python tools/release_journal.py abort          # 把版本产物退回发布前
  python tools/release_journal.py selftest       # 自检（不碰真实仓库）
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
from datetime import datetime

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

# 这些文件会被「递增版本」改写，是回滚的全部对象。
# 注意这里不含构建产物（exe / web/dist），它们不进版本库，回滚也没有意义。
TRACKED = [
    'version/state.json',
    'version/history.json',
    'version/CHANGELOG.md',
    'version/NEXT.md',
    'server/version_gen.go',
    'server/webroot/index.html',
]

JOURNAL_REL = os.path.join('version', '.release-in-progress')
META = 'meta.json'


def journal_dir(root=ROOT):
    return os.path.join(root, JOURNAL_REL)


def _read(path):
    with open(path, 'r', encoding='utf-8') as f:
        return f.read()


def _write(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    tmp = path + '.tmp'
    with open(tmp, 'w', encoding='utf-8', newline='\n') as f:
        f.write(text)
    os.replace(tmp, path)


def _git(root, *args):
    """读 git 信息；失败返回空串（发布前置检查会单独拦真实错误）。"""
    try:
        out = subprocess.run(['git', '-C', root] + list(args),
                             capture_output=True, check=False)
        if out.returncode != 0:
            return ''
        return out.stdout.decode('utf-8', 'replace').strip()
    except OSError:
        return ''


def _state(root=ROOT):
    try:
        return json.loads(_read(os.path.join(root, 'version', 'state.json')))
    except (OSError, ValueError):
        return {}


def _latest_tag(root=ROOT):
    return _git(root, 'describe', '--tags', '--abbrev=0') or ''


def _note_preview(root=ROOT):
    """取本次更新说明的第一行有内容的文字，便于 status 里认出现场。"""
    try:
        raw = _read(os.path.join(root, 'version', 'NEXT.md'))
    except OSError:
        return ''
    inside = False
    for line in raw.splitlines():
        s = line.strip()
        if s.startswith('<!--'):
            inside = not s.endswith('-->')
            continue
        if inside or not s or s.startswith('<!--'):
            continue
        return s.lstrip('# ').strip()
    return ''


def begin(root=ROOT):
    """建立发布现场。已存在则不覆盖——避免把「真正的发布前状态」冲掉。"""
    d = journal_dir(root)
    if os.path.isdir(d):
        return {'created': False, 'reason': '已存在发布现场（上次未完成）', 'dir': d}

    os.makedirs(d, exist_ok=True)
    for rel in TRACKED:
        src = os.path.join(root, rel)
        if not os.path.isfile(src):
            continue
        dst = os.path.join(d, rel)
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        shutil.copy2(src, dst)

    st = _state(root)
    meta = {
        'started_at': datetime.now().strftime('%Y-%m-%d %H:%M:%S'),
        'head': _git(root, 'rev-parse', 'HEAD'),
        'branch': _git(root, 'rev-parse', '--abbrev-ref', 'HEAD'),
        'prev_version': st.get('version', ''),
        'prev_count': st.get('count', 0),
        'latest_tag': _latest_tag(root),
        'note': _note_preview(root),
        'committed': False,
        'version': '',
        'tag': '',
    }
    _write(os.path.join(d, META), json.dumps(meta, ensure_ascii=False, indent=2) + '\n')
    return {'created': True, 'dir': d, 'meta': meta}


def _meta(root=ROOT):
    try:
        return json.loads(_read(os.path.join(journal_dir(root), META)))
    except (OSError, ValueError):
        return None


def status(root=ROOT):
    """返回现场摘要；没有现场时 pending 为 False。"""
    d = journal_dir(root)
    if not os.path.isdir(d):
        return {'pending': False, 'latest_tag': _latest_tag(root),
                'version': _state(root).get('version', '')}
    m = _meta(root) or {}
    st = _state(root)
    pending_version = st.get('version', '')
    return {
        'pending': True,
        'started_at': m.get('started_at', ''),
        'head': m.get('head', ''),
        'branch': m.get('branch', ''),
        'prev_version': m.get('prev_version', ''),
        'prev_count': m.get('prev_count', 0),
        'prev_note': m.get('note', ''),
        'latest_tag': m.get('latest_tag', '') or _latest_tag(root),
        'committed': bool(m.get('committed')),
        'committed_version': m.get('version', ''),
        'committed_tag': m.get('tag', ''),
        'version': pending_version,
        'note': _note_preview(root),
        'current_tag': _latest_tag(root),
    }


def mark_committed(root=ROOT, version='', tag=''):
    """提交/打标签成功后立刻记账：此后 abort 不再自动回滚（否则会与已提交内容打架）。"""
    d = journal_dir(root)
    if not os.path.isdir(d):
        return False
    m = _meta(root) or {}
    m['committed'] = True
    m['version'] = version
    m['tag'] = tag
    m['committed_at'] = datetime.now().strftime('%Y-%m-%d %H:%M:%S')
    _write(os.path.join(d, META), json.dumps(m, ensure_ascii=False, indent=2) + '\n')
    return True


def abort(root=ROOT, force=False):
    """把版本产物退回发布前。已提交过的现场默认拒绝，必须显式 force。"""
    d = journal_dir(root)
    if not os.path.isdir(d):
        return {'aborted': False, 'reason': '没有发布现场'}
    m = _meta(root) or {}
    if m.get('committed') and not force:
        return {'aborted': False, 'reason': 'already-committed',
                'version': m.get('version', ''), 'tag': m.get('tag', '')}

    restored = []
    for rel in TRACKED:
        src = os.path.join(d, rel)
        if not os.path.isfile(src):
            continue
        dst = os.path.join(root, rel)
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        shutil.copy2(src, dst)
        restored.append(rel)

    shutil.rmtree(d, ignore_errors=True)
    return {'aborted': True, 'restored': restored,
            'version': _state(root).get('version', '')}


def finish(root=ROOT):
    """发布成功后清理现场。"""
    d = journal_dir(root)
    existed = os.path.isdir(d)
    shutil.rmtree(d, ignore_errors=True)
    return existed


# ---------------------------------------------------------------- 自检
def selftest():
    """在临时目录里跑完整流程：begin → 改文件 → abort 必须逐字节还原。"""
    import tempfile
    failures = []

    def check(cond, msg):
        if not cond:
            failures.append(msg)

    with tempfile.TemporaryDirectory() as tmp:
        # 造一个最小仓库：只要 TRACKED 里的文件 + 版本状态
        for rel in TRACKED:
            p = os.path.join(tmp, rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'w', encoding='utf-8') as f:
                f.write(f'original:{rel}\n')
        _write(os.path.join(tmp, 'version', 'state.json'),
               json.dumps({'count': 7, 'version': '1.0.0.7', 'note': '旧说明'},
                          ensure_ascii=False))

        before = {rel: _read(os.path.join(tmp, rel)) for rel in TRACKED}

        r = begin(tmp)
        check(r['created'] is True, 'begin 应建立现场')
        check(os.path.isdir(journal_dir(tmp)), '现场目录不存在')
        # begin 幂等：第二次不能覆盖
        check(begin(tmp)['created'] is False, 'begin 重复调用应拒绝覆盖')

        # 模拟「递增版本」：改写全部版本产物 + 清空 NEXT.md
        for rel in TRACKED:
            _write(os.path.join(tmp, rel), f'changed:{rel}\n')
        _write(os.path.join(tmp, 'version', 'state.json'),
               json.dumps({'count': 8, 'version': '1.0.0.8', 'note': '新说明'},
                          ensure_ascii=False))
        check(_state(tmp).get('version') == '1.0.0.8', '模拟递增失败')

        a = abort(tmp)
        check(a.get('aborted') is True, f'abort 应成功: {a}')
        for rel in TRACKED:
            now = _read(os.path.join(tmp, rel))
            check(now == before[rel], f'abort 后 {rel} 未还原')
        check(not os.path.isdir(journal_dir(tmp)), 'abort 后现场目录应删除')

        # 已提交现场：默认拒绝 abort，force 才还原
        begin(tmp)
        for rel in TRACKED:
            _write(os.path.join(tmp, rel), f'changed2:{rel}\n')
        mark_committed(tmp, '1.0.0.9', 'v1.0.0.9')
        st = status(tmp)
        check(st['pending'] is True and st['committed'] is True, f'status 未反映已提交: {st}')
        refused = abort(tmp)
        check(refused.get('aborted') is False and refused.get('reason') == 'already-committed',
              f'已提交现场不应自动回滚: {refused}')
        forced = abort(tmp, force=True)
        check(forced.get('aborted') is True, f'force abort 应还原: {forced}')
        for rel in TRACKED:
            check(_read(os.path.join(tmp, rel)) == before[rel], f'force abort 后 {rel} 未还原')

        # finish 清场
        begin(tmp)
        check(finish(tmp) is True, 'finish 应删除现场')
        check(not os.path.isdir(journal_dir(tmp)), 'finish 后现场目录应删除')
        check(finish(tmp) is False, '无现场时 finish 应返回 False')

    if failures:
        print('release_journal 自检失败：', file=sys.stderr)
        for f in failures:
            print('  - ' + f, file=sys.stderr)
        return 1
    print('release_journal 自检通过（begin/status/abort/finish 全流程）')
    return 0


def main(argv=None):
    ap = argparse.ArgumentParser(description='发布中断现场管理')
    sub = ap.add_subparsers(dest='cmd', required=True)
    sub.add_parser('begin')
    sub.add_parser('status')
    sub.add_parser('finish')
    sub.add_parser('selftest')
    p = sub.add_parser('mark-committed')
    p.add_argument('--version', default='')
    p.add_argument('--tag', default='')
    p = sub.add_parser('abort')
    p.add_argument('--force', action='store_true')
    p.add_argument('--json', action='store_true')

    a = ap.parse_args(argv)

    if a.cmd == 'begin':
        r = begin()
        print(json.dumps(r, ensure_ascii=False))
        return 0
    if a.cmd == 'status':
        print(json.dumps(status(), ensure_ascii=False))
        return 0
    if a.cmd == 'mark-committed':
        mark_committed(version=a.version, tag=a.tag)
        return 0
    if a.cmd == 'finish':
        finish()
        return 0
    if a.cmd == 'abort':
        r = abort(force=a.force)
        if a.json:
            print(json.dumps(r, ensure_ascii=False))
        else:
            if r.get('aborted'):
                print('已回滚：' + '、'.join(r.get('restored') or []))
                print(f'版本号退回 {r.get("version") or "(未知)"}')
            elif r.get('reason') == 'already-committed':
                print('这次发布已经提交过（' + (r.get('tag') or r.get('version') or '') + '），'
                      '不再自动回滚。请手动处理该提交和标签，或加 --force 强制还原版本产物。',
                      file=sys.stderr)
            else:
                print(r.get('reason') or '没有发布现场', file=sys.stderr)
        return 0 if r.get('aborted') else 2
    if a.cmd == 'selftest':
        return selftest()
    return 1


if __name__ == '__main__':
    sys.exit(main())
