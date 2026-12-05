#!/usr/bin/env python3
"""版本号与更新说明管理（每次编译自动递增）。

规则：版本号从 1.0.0.1 起，每次编译 +1，最低位逢十向前进一位：
    1.0.0.1 … 1.0.0.9 → 1.0.1.0 → 1.0.9.9 → 1.1.0.0 → 1.9.9.9 → 2.0.0.0
即第 10 次编译进第三段、第 100 次进第二段、第 1000 次进第一段。

用法：
  python tools/version.py current              # 打印当前版本（不递增）
  python tools/version.py bump [--build HASH]  # 递增 + 归档更新说明 + 生成 Go 源码
  python tools/version.py selftest             # 暴力测试（进位/状态/并发/归档）

更新说明：编译前把本次说明写进 version/NEXT.md（支持多行 Markdown）。
bump 会把它归档进 history.json / CHANGELOG.md，然后重置 NEXT.md 为模板。
留空则记为「常规构建（未填写更新说明）」。

并发安全：用 O_CREAT|O_EXCL 独占锁文件 + 原子 os.replace 写状态，
多进程同时编译也不会产生重复版本号。
"""
import argparse
import json
import os
import random
import re
import sys
import threading
import time
from datetime import datetime

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
VERSION_DIR = os.path.join(ROOT, 'version')
STATE = 'state.json'
HISTORY = 'history.json'
CHANGELOG = 'CHANGELOG.md'
NEXT = 'NEXT.md'
LOCK = '.lock'
GEN_GO = os.path.join(ROOT, 'server', 'version_gen.go')

NEXT_TEMPLATE = ('<!-- 在这里写下「下一次编译」的更新说明，编译时会自动归档并清空本文件。\n'
                 '     支持多行 Markdown；留空则记为「常规构建（未填写更新说明）」。 -->\n')
DEFAULT_NOTE = '常规构建（未填写更新说明）'
COMMENT_RE = re.compile(r'<!--.*?-->', re.S)
CHANGELOG_HEADER = ('# 更新日志\n\n'
                    '_每次编译自动追加，最新在最上。说明来源：version/NEXT.md_\n\n')


# ---------------------------------------------------------------- 进位算法
def version_for_count(count):
    """编译序号 -> 四段版本号。count 从 1 开始，逢十进位。"""
    if not isinstance(count, int) or count < 1:
        raise ValueError('count 必须是 >= 1 的整数')
    d4 = count % 10
    n = count // 10
    d3 = n % 10
    n //= 10
    d2 = n % 10
    n //= 10
    d1 = 1 + n
    return f'{d1}.{d2}.{d3}.{d4}'


def version_tuple(v):
    return tuple(int(x) for x in v.split('.'))


def go_quote(s):
    """生成 Go 双引号字符串字面量（避免反引号/原始字符串带来的转义坑）。"""
    return '"' + (str(s)
                  .replace('\\', '\\\\')
                  .replace('"', '\\"')
                  .replace('\n', '\\n')
                  .replace('\r', '\\r')
                  .replace('\t', '\\t')) + '"'


# ---------------------------------------------------------------- 文件读写
def _path(root, name):
    return os.path.join(root or VERSION_DIR, name)


def read_json(path, default):
    try:
        with open(path, 'r', encoding='utf-8') as f:
            return json.load(f)
    except (OSError, ValueError):
        return default


def atomic_write(path, text):
    tmp = path + '.tmp'
    with open(tmp, 'w', encoding='utf-8', newline='\n') as f:
        f.write(text)
    os.replace(tmp, path)


class FileLock:
    """跨平台独占锁：O_CREAT|O_EXCL 建锁文件，陈旧锁自动清理。

    高并发下 O_EXCL 抢锁容易让个别线程持续饥饿，因此用「随机抖动退避 +
    足够多次重试」保证每个等待者最终都能拿到锁，而不是撞号或超时丢号。
    """

    # __init__ 初始化对应状态或数据。
    def __init__(self, root, stale_seconds=30, retries=1500):
        self.path = _path(root, LOCK)
        self.stale = stale_seconds
        self.retries = retries

    # __enter__ 进入对应状态或数据。
    def __enter__(self):
        for attempt in range(self.retries):
            try:
                fd = os.open(self.path, os.O_CREAT | os.O_EXCL | os.O_WRONLY)
                os.write(fd, str(os.getpid()).encode())
                os.close(fd)
                return self
            except FileExistsError:
                try:
                    if time.time() - os.path.getmtime(self.path) > self.stale:
                        os.remove(self.path)
                        continue
                except OSError:
                    pass
                # 抖动退避：前 20 次快速重试，之后逐步放宽，避免同频碰撞
                time.sleep(0.002 + random.random() * (0.004 if attempt < 20 else 0.015))
        raise RuntimeError('获取版本锁超时（可能存在并发编译或残留锁文件）')

    # 退出上下文时删除临时文件，异常继续向上抛出。
    def __exit__(self, *exc):
        try:
            os.remove(self.path)
        except OSError:
            pass
        return False


# ---------------------------------------------------------------- 核心流程
def read_state(root=None):
    st = read_json(_path(root, STATE), {})
    return {
        'count': int(st.get('count', 0)),
        'version': st.get('version', ''),
        'updated_at': st.get('updated_at', ''),
        'build': st.get('build', ''),
        'note': st.get('note', ''),
    }


ALLOWED_SECTIONS = ('优化', '修复', '新增')


def validate_note(note):
    """发布说明必须按「优化 / 修复 / 新增」分段。

    这条规则 CI 也会查（release.yml 生成说明那一步），但只靠 CI 太晚：
    release.sh 已经把提交和标签推上去了，CI 一挂就得补提交、挪标签。
    在本地递增版本时先拦一次，错误在 push 之前暴露。
    """
    text = (note or '').strip()
    if not text or text == DEFAULT_NOTE:
        return
    headings = [line[3:].strip() for line in text.splitlines() if line.startswith('## ')]
    if not headings:
        raise SystemExit(
            'version/NEXT.md 缺少段标题：必须用「## 优化 / ## 修复 / ## 新增」分段，'
            '只写列表项会被 CI 拒绝（本次未递增版本）')
    bad = [h for h in headings if h not in ALLOWED_SECTIONS]
    if bad:
        raise SystemExit(
            'version/NEXT.md 只允许「优化 / 修复 / 新增」三段，发现：' + '、'.join(bad))


# read_note 读版本说明并去掉注释行，为空时用默认文案。
def read_note(root=None):
    p = _path(root, NEXT)
    try:
        with open(p, 'r', encoding='utf-8') as f:
            raw = f.read()
    except OSError:
        return DEFAULT_NOTE
    txt = COMMENT_RE.sub('', raw).strip()
    return txt or DEFAULT_NOTE


# generate_go 生成内嵌版本号、构建信息与历史记录的 Go 源文件。
def generate_go(version, count, ts, note, history, build='', out=None):
    payload = json.dumps(history, ensure_ascii=False, separators=(',', ':'))
    lines = [
        '// Code generated by tools/version.py; DO NOT EDIT.',
        'package main',
        '',
        '// buildVersion 可通过 go build -ldflags "-X main.buildVersion=..." 覆盖。',
        f'var buildVersion = {go_quote(version)}',
        '',
        f'const appVersionCount = {count}',
        f'const appVersionTime = {go_quote(ts)}',
        f'const appVersionNote = {go_quote(note)}',
        f'const appVersionBuild = {go_quote(build)}',
        f'const appVersionHistoryJSON = {go_quote(payload)}',
        '',
    ]
    target = out or GEN_GO
    os.makedirs(os.path.dirname(target), exist_ok=True)
    atomic_write(target, '\n'.join(lines))


def append_changelog(root, entry):
    """增量把新条目插到 CHANGELOG 头部。

    早期实现每次都遍历全部 history 重新生成整篇日志（O(n²)），
    2000 次连续编译要两分钟；改为只格式化本次条目 + 一次字符串拼接，
    连续编译保持线性开销。
    """
    p = _path(root, CHANGELOG)
    try:
        with open(p, 'r', encoding='utf-8') as f:
            old = f.read()
    except OSError:
        old = ''
    block = (f"## {entry['version']} · {entry['time']}\n\n"
             f"{entry.get('note') or DEFAULT_NOTE}\n\n"
             + (f"前端构建：`{entry['build']}`\n\n" if entry.get('build') else '')
             + '---\n\n')
    if old.startswith(CHANGELOG_HEADER):
        content = CHANGELOG_HEADER + block + old[len(CHANGELOG_HEADER):]
    else:
        content = CHANGELOG_HEADER + block + old
    atomic_write(p, content)


# bump 触发对应状态或数据。
def bump(root=None, build='', note_override=None, write_go=True, quiet=False):
    """递增一次版本，归档更新说明，生成 Go 源码。返回新 state。"""
    root = root or VERSION_DIR
    os.makedirs(root, exist_ok=True)
    with FileLock(root):
        state = read_state(root)
        history = read_json(_path(root, HISTORY), [])
        count = state['count'] + 1
        version = version_for_count(count)
        ts = datetime.now().strftime('%Y-%m-%d %H:%M:%S')
        note = note_override if note_override is not None else read_note(root)
        validate_note(note)

        entry = {'version': version, 'count': count, 'time': ts,
                 'note': note, 'build': build or ''}
        history.append(entry)

        new_state = {'count': count, 'version': version, 'updated_at': ts,
                     'build': build or '', 'note': note}
        atomic_write(_path(root, STATE), json.dumps(new_state, ensure_ascii=False, indent=2) + '\n')
        atomic_write(_path(root, HISTORY), json.dumps(history, ensure_ascii=False, indent=2) + '\n')
        append_changelog(root, entry)
        atomic_write(_path(root, NEXT), NEXT_TEMPLATE)
        if write_go:
            generate_go(version, count, ts, note, history, build or '')

    if not quiet:
        print(f'版本 {version}（第 {count} 次编译）· {note.splitlines()[0][:60]}')
    return new_state


# ---------------------------------------------------------------- 暴力测试
def selftest():
    failures = []

    def check(cond, msg):
        if not cond:
            failures.append(msg)

    # 1) 进位边界表
    boundary = {
        1: '1.0.0.1', 2: '1.0.0.2', 9: '1.0.0.9', 10: '1.0.1.0',
        11: '1.0.1.1', 19: '1.0.1.9', 20: '1.0.2.0', 99: '1.0.9.9',
        100: '1.1.0.0', 101: '1.1.0.1', 999: '1.9.9.9',
        1000: '2.0.0.0', 1001: '2.0.0.1', 10000: '11.0.0.0',
    }
    for c, want in boundary.items():
        got = version_for_count(c)
        check(got == want, f'边界 count={c}: got {got}, want {want}')
    print(f'[1/6] 进位边界 {len(boundary)} 例 OK')

    # 2) 1..20000 全覆盖：格式 / 严格递增 / 无重复
    seen = set()
    prev = (0, 0, 0, 0)
    pat = re.compile(r'^\d+\.\d+\.\d+\.\d+$')
    for c in range(1, 20001):
        v = version_for_count(c)
        if not pat.match(v):
            failures.append(f'格式非法 count={c}: {v}')
            break
        t = version_tuple(v)
        if t <= prev:
            failures.append(f'非严格递增 count={c}: {v}')
            break
        if v in seen:
            failures.append(f'重复版本 count={c}: {v}')
            break
        seen.add(v)
        prev = t
    check(len(seen) == 20000, f'唯一版本数 {len(seen)} != 20000')
    print('[2/6] 1..20000 全覆盖：格式/递增/唯一 OK')

    # 3) 大数与非法输入
    check(version_for_count(10 ** 6) == '1001.0.0.0', '10^6 进位错误')
    for bad in (0, -1, 1.5, '1', None):
        try:
            version_for_count(bad)
            failures.append(f'非法输入未拒绝: {bad!r}')
        except (ValueError, TypeError):
            pass
    print('[3/6] 大数 10^6 与非法输入 OK')

    # 4) 状态读写 2000 次（临时目录，不污染真实版本）
    import tempfile
    import shutil
    tmp = tempfile.mkdtemp(prefix='xy-ver-selftest-')
    try:
        atomic_write(os.path.join(tmp, NEXT), NEXT_TEMPLATE + '## 修复\n\n- selftest note\n')
        for i in range(1, 2001):
            st = bump(root=tmp, build=f'hash{i}', write_go=False, quiet=True)
            check(st['count'] == i, f'状态 count {st["count"]} != {i}')
            check(st['version'] == version_for_count(i), f'状态版本不一致 @{i}')
        hist = read_json(os.path.join(tmp, HISTORY), [])
        check(len(hist) == 2000, f'历史条数 {len(hist)} != 2000')
        check(len({h['version'] for h in hist}) == 2000, '历史存在重复版本')
        check(hist[0]['note'].endswith('selftest note'), '首次更新说明未归档')
        # 说明格式校验：缺段标题、段名不在白名单都必须拒绝，且允许默认说明
        for bad_note in ('- 只有列表项', '## 其它\n\n- x'):
            try:
                validate_note(bad_note)
                failures.append(f'说明格式未拒绝: {bad_note!r}')
            except SystemExit:
                pass
        validate_note('## 优化\n\n- 正常')
        validate_note(DEFAULT_NOTE)
        check(all(h['note'] == DEFAULT_NOTE for h in hist[1:5]), 'NEXT.md 未正确重置')
        check(os.path.isfile(os.path.join(tmp, CHANGELOG)), '缺少 CHANGELOG.md')
        print('[4/6] 2000 次连续 bump：状态/历史/说明归档 OK')
    finally:
        shutil.rmtree(tmp, ignore_errors=True)

    # 5) 16 线程并发 bump：不产生重复版本、count 精确
    tmp2 = tempfile.mkdtemp(prefix='xy-ver-concurrent-')
    try:
        atomic_write(os.path.join(tmp2, NEXT), NEXT_TEMPLATE)
        errors = []

        def worker():
            try:
                for _ in range(20):
                    bump(root=tmp2, write_go=False, quiet=True)
            except Exception as e:  # noqa: BLE001
                errors.append(repr(e))

        threads = [threading.Thread(target=worker) for _ in range(16)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        check(not errors, f'并发异常: {errors[:3]}')
        st = read_state(tmp2)
        hist = read_json(os.path.join(tmp2, HISTORY), [])
        check(st['count'] == 320, f'并发后 count={st["count"]} != 320')
        check(len(hist) == 320, f'并发后历史 {len(hist)} != 320')
        check(len({h['version'] for h in hist}) == len(hist), '并发产生重复版本号')
        check(st['version'] == version_for_count(320), '并发后版本与 count 不一致')
        print('[5/6] 16 线程 × 20 次并发：无重复/无丢失 OK')
    finally:
        shutil.rmtree(tmp2, ignore_errors=True)

    # 6) Go 字面量转义
    tricky = '引号" 反斜杠\\ 换行\n 制表\t 中文 `反引号`'
    q = go_quote(tricky)
    check(q.startswith('"') and q.endswith('"'), 'Go 引号未闭合')
    check('\\"' in q and '\\\\' in q and '\\n' in q, 'Go 转义不完整')

    # 真正走一遍生成路径，防止「参数遮蔽函数」这类只在写 Go 时才炸的问题
    import tempfile as _tf
    import shutil as _sh
    tdir = _tf.mkdtemp(prefix='xy-ver-go-')
    try:
        gout = os.path.join(tdir, 'version_gen.go')
        generate_go('1.0.0.1', 1, '2026-11-15 02:00:00', tricky,
                    [{'version': '1.0.0.1', 'count': 1, 'time': '2026-11-15 02:00:00',
                      'note': tricky, 'build': 'abc123'}], 'abc123', out=gout)
        with open(gout, 'r', encoding='utf-8') as f:
            src = f.read()
        check('package main' in src, '生成文件缺少 package')
        check('var buildVersion = "1.0.0.1"' in src, '生成文件缺少版本变量')
        check('appVersionHistoryJSON' in src and 'appVersionBuild' in src, '生成文件缺少历史/构建常量')
        check(src.count('\n') >= 9, '生成文件行数异常')
    finally:
        _sh.rmtree(tdir, ignore_errors=True)
    print('[6/6] Go 字面量转义 + 源码生成 OK')

    if failures:
        print(f'\nFAILED: {len(failures)} 项')
        for f in failures[:20]:
            print('  - ' + f)
        return 1
    print('\nALL PASS: 版本号暴力测试全部通过')
    return 0


# main 运行当前组件或脚本的主流程。
def main():
    ap = argparse.ArgumentParser(description='版本号与更新说明管理')
    ap.add_argument('cmd', nargs='?', default='current',
                    choices=['current', 'bump', 'selftest'])
    ap.add_argument('--build', default='', help='本次前端内容哈希，写入历史')
    ap.add_argument('--note', default=None, help='覆盖 NEXT.md 的更新说明')
    ap.add_argument('--skip-go', action='store_true', help='不生成 server/version_gen.go')
    args = ap.parse_args()

    if args.cmd == 'selftest':
        return selftest()
    if args.cmd == 'current':
        st = read_state()
        print(st['version'] or '1.0.0.1(未编译)')
        return 0
    bump(build=args.build, note_override=args.note, write_go=not args.skip_go)
    return 0


if __name__ == '__main__':
    sys.exit(main())
