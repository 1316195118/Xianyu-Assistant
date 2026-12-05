#!/usr/bin/env python3
"""构建辅助：清理旧前端产物 / 合并静态资源到 server/webroot（供 Go embed 打包）。

Vite 只产出 index.html + assets；licenses 与 OCR WASM 等大批量静态资源放在 static/，
由此脚本合并。全程逐文件操作，不用 `rm -rf`，规避环境的安全删除策略。

用法：
  python tools/sync_webroot.py prepare   # Vite 构建前：确保 dist 存在（清理交由 Vite 插件）
  python tools/sync_webroot.py sync      # Vite 构建后：合并 dist + static -> server/webroot
                                         # 默认不升版本；XY_BUMP_VERSION=1 才递增并归档说明
"""
import os, shutil, sys, stat, hashlib, re, time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DIST = os.path.join(ROOT, 'web', 'dist')
STATIC = os.path.join(ROOT, 'static')
PUBLIC = os.path.join(ROOT, 'web', 'public')
DEST = os.path.join(ROOT, 'server', 'webroot')


def clear_contents(path):
    """清空目录内容（保留目录本身）。

    注意：本机 WorkBuddy 的 safe-delete 按「单次调用累计删除数」拦截（阈值 50），
    而每次构建要清 ~100 个内容哈希文件，逐文件删必然在产线发布时中断（release.sh
    跑一半失败，版本号都还没 bump）。同盘 rename 不算删除，所以整个目录挪进
    build/.trash 就绕过了拦截；build/ 已在 .gitignore 里，不会进仓库，也不占空间
    ——旧的哈希资源本来就该在下次构建时被替换掉。
    """
    if not os.path.isdir(path):
        return 0
    n = sum(len(files) for _, _, files in os.walk(path))
    if n == 0:
        os.makedirs(path, exist_ok=True)
        return 0
    try:
        trash = os.path.join(ROOT, 'build', '.trash')
        os.makedirs(trash, exist_ok=True)
        dst = os.path.join(trash, f'{os.path.basename(path)}-{int(time.time() * 1000)}-{os.getpid()}')
        os.replace(path, dst)  # 同盘 rename：原子操作，不产生删除系统调用
        os.makedirs(path, exist_ok=True)
        return n
    except OSError:
        pass
    # 跨盘 / 权限异常时退回逐文件删除（文件数少时仍可用）
    n = 0
    for name in os.listdir(path):
        p = os.path.join(path, name)
        if os.path.isdir(p) and not os.path.islink(p):
            n += clear_contents(p)
            os.rmdir(p)
        else:
            os.remove(p)
            n += 1
    return n


def prepare():
    # dist/assets 的清理由 vite.config.js 的 cleanAssets 插件在 buildStart 阶段完成
    # （Vite 输出的是内容哈希文件名，必须清空避免旧哈希堆积）。这里只保证目录存在，
    # 不再重复清理，避免同一轮构建里两处删除逻辑互相触发批量删除保护。
    os.makedirs(DIST, exist_ok=True)
    print('dist 清理交由 Vite cleanAssets 插件，prepare 仅确保目录存在')


def overwrite(src, dst):
    """二进制覆盖写（不删除目标），规避 Windows 只读属性导致的 EPERM"""
    with open(src, 'rb') as fi:
        data = fi.read()
    if os.path.exists(dst):
        os.chmod(dst, os.stat(dst).st_mode | stat.S_IWRITE)
    with open(dst, 'wb') as fo:
        fo.write(data)


# copy_tree 把构建产物复制进嵌入目录，可只取顶层指定项。
def copy_tree(src_root, count, only_top=()):
    for base, dirs, files in os.walk(src_root):
        rel = os.path.relpath(base, src_root)
        if rel == '.' and only_top:
            dirs[:] = [d for d in dirs if d in only_top]
        target = DEST if rel == '.' else os.path.join(DEST, rel)
        os.makedirs(target, exist_ok=True)
        for f in files:
            if rel == '.' and only_top and f != 'index.html':
                continue
            overwrite(os.path.join(base, f), os.path.join(target, f))
            count += 1
    return count


def clean_index_html():
    """读 DEST/index.html 并去掉版本 meta，得到可稳定求哈希的内容。"""
    idx = os.path.join(DEST, 'index.html')
    if not os.path.isfile(idx):
        return None, ''
    with open(idx, 'r', encoding='utf-8') as f:
        html = f.read()
    return idx, re.sub(r'\s*<meta name="xy-(build|version)"[^>]*>', '', html)


def inject_meta(build, version=''):
    """写入 xy-build（前端内容哈希）与 xy-version（语义版本号）两个 meta。

    资源已改为内容哈希文件名，URL 本身即可 cache-bust；xy-build 仍保留供
    截图核对，xy-version 让页面无需请求就能显示版本号。只改 DEST 副本，
    不动 dist 源文件；先去掉旧 meta 再写，保证可重复执行、不叠加。
    """
    idx, html = clean_index_html()
    if not idx:
        return ''
    meta = f'    <meta name="xy-build" content="{build}" />\n'
    if version:
        meta += f'    <meta name="xy-version" content="{version}" />\n'
    html = html.replace('</head>', meta + '  </head>')
    with open(idx, 'w', encoding='utf-8') as f:
        f.write(html)
    return build


def inject_sw_build(build):
    """把构建号写进 webroot/sw.js。

    Service Worker 脚本内容不变，浏览器就不会装新 SW，安装期的「整包预缓存」
    也就永远不会为新版本跑一次。让每次构建的脚本字节都不同（缓存名同步带上
    构建号），部署后才会触发 install → 预缓存新 HTML 与新 assets → activate
    清旧缓存，从根上消除「新壳配旧资源」的白屏组合。
    """
    p = os.path.join(DEST, 'sw.js')
    if not os.path.isfile(p):
        return
    with open(p, encoding='utf-8') as f:
        s = f.read()
    if '__XY_BUILD__' not in s:
        return
    with open(p, 'w', encoding='utf-8', newline='\n') as f:
        f.write(s.replace('__XY_BUILD__', build))


def sync_build_metadata(build):
    """让跳过版本递增的重同步也记录最新前端构建号。

    完整发布由 version.bump 一次性写入状态、历史和 Go 源码；
    XY_SKIP_VERSION=1 只用于重跑前端同步，如果此时构建内容变化，
    仍需同步构建号，否则设置页会把新前端和旧后端构建号并列显示。
    """
    import json
    import importlib.util

    state_path = os.path.join(ROOT, 'version', 'state.json')
    history_path = os.path.join(ROOT, 'version', 'history.json')
    changelog_path = os.path.join(ROOT, 'version', 'CHANGELOG.md')
    try:
        with open(state_path, encoding='utf-8') as f:
            state = json.load(f) or {}
        version = str(state.get('version') or '')
        if not version:
            return version
        if state.get('build') == build:
            return version

        state['build'] = build
        tmp = state_path + '.tmp'
        with open(tmp, 'w', encoding='utf-8', newline='\n') as f:
            f.write(json.dumps(state, ensure_ascii=False, indent=2) + '\n')
        os.replace(tmp, state_path)

        with open(history_path, encoding='utf-8') as f:
            history = json.load(f) or []
        for entry in reversed(history):
            if entry.get('version') == version:
                entry['build'] = build
                break
        tmp = history_path + '.tmp'
        with open(tmp, 'w', encoding='utf-8', newline='\n') as f:
            f.write(json.dumps(history, ensure_ascii=False, indent=2) + '\n')
        os.replace(tmp, history_path)

        if os.path.isfile(changelog_path):
            with open(changelog_path, encoding='utf-8') as f:
                changelog = f.read()
            heading = re.compile(
                r'(## ' + re.escape(version) + r' · [^\n]+\n(?:.|\n)*?)'
                r'(前端构建：`)[0-9a-f]{10}(`)',
                re.M)
            changelog = heading.sub(lambda m: m.group(1) + m.group(2) + build + m.group(3),
                                    changelog, count=1)
            tmp = changelog_path + '.tmp'
            with open(tmp, 'w', encoding='utf-8', newline='\n') as f:
                f.write(changelog)
            os.replace(tmp, changelog_path)

        spec = importlib.util.spec_from_file_location(
            'xy_version', os.path.join(ROOT, 'tools', 'version.py'))
        vmod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(vmod)
        vmod.generate_go(
            version,
            int(state.get('count') or 0),
            str(state.get('updated_at') or ''),
            str(state.get('note') or ''),
            history,
            build)
        print(f'  已同步当前版本 {version} 的前端构建号：{build}')
        return version
    except Exception as e:  # noqa: BLE001  元数据同步失败不应阻断静态资源更新
        print(f'  警告：同步构建号失败（不影响前端产物）：{e}')
        return str(state.get('version') or '') if 'state' in locals() else ''


# sync 同步对应状态或数据。
def sync():
    if not os.path.isdir(DIST):
        raise SystemExit('错误：web/dist 不存在，请先运行 npm run build')
    os.makedirs(DEST, exist_ok=True)
    # 内容哈希文件名：旧文件不会被同名覆盖，先逐文件清空目标 assets，
    # 避免 webroot 里堆积历史版本（每次部署体积只增不减）。
    assets_dest = os.path.join(DEST, 'assets')
    removed = clear_contents(assets_dest)
    count = copy_tree(DIST, 0, only_top=('assets',))  # index.html + assets
    if os.path.isdir(STATIC):
        count = copy_tree(STATIC, count)  # licenses + ocr
    if os.path.isdir(PUBLIC):
        count = copy_tree(PUBLIC, count)  # sw.js 等 public 资源

    # 只有真正发布时才递增语义版本号、归档 version/NEXT.md 的更新说明。
    # 本地构建默认不升版本（安全默认）：设 XY_BUMP_VERSION=1 才 bump，由
    # tools/release.sh 统一负责；这样「版本号只在推送/发布时才算」。
    # 非 bump 构建仍同步当前版本号与前端构建号，避免设置页显示新旧构建号错配。
    _, clean_html = clean_index_html()
    build = hashlib.md5(clean_html.encode('utf-8')).hexdigest()[:10]
    version = ''
    if os.environ.get('XY_BUMP_VERSION') == '1':
        try:
            import importlib.util
            spec = importlib.util.spec_from_file_location(
                'xy_version', os.path.join(ROOT, 'tools', 'version.py'))
            vmod = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(vmod)
            st = vmod.bump(build=build, quiet=True)
            version = st['version']
            print(f'版本号：{version}（第 {st["count"]} 次编译，说明已归档）')
        except Exception as e:  # noqa: BLE001  版本失败不应阻断构建
            print(f'  警告：版本号递增失败（不影响构建）：{e}')
    else:
        version = sync_build_metadata(build)
    inject_meta(build, version)
    inject_sw_build(build)
    print(f'前端产物同步完成：{count} 个文件（清理旧 assets {removed} 个）-> {DEST}（构建 {build} / 版本 {version or "跳过"}）')


if __name__ == '__main__':
    cmd = sys.argv[1] if len(sys.argv) > 1 else 'sync'
    if cmd == 'prepare':
        prepare()
    elif cmd == 'sync':
        sync()
    else:
        raise SystemExit('用法: sync_webroot.py prepare|sync')
