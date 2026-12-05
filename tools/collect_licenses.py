#!/usr/bin/env python3
"""收集 Go、npm 与数据组件的许可证声明，并生成可随二进制分发的清单。

清单以 Go 模块图和 npm 锁文件为事实源，避免手工维护白名单时漏掉传递依赖。
构建时由 build.sh 调用；生成的 static/licenses/ 会由 sync_webroot.py 合并到
Go 嵌入目录，因此单独分发可执行文件时仍能查看第三方许可证。
"""
import json
import os
import re
import stat
import subprocess
import urllib.request


# write_bytes 覆盖写入许可证文件，并处理模块缓存文件可能带有的只读属性。
def write_bytes(path, data):
    """覆盖写入文件，并清除 Go 模块缓存常见的只读属性。"""
    if os.path.exists(path):
        os.chmod(path, os.stat(path).st_mode | stat.S_IWRITE)
    with open(path, 'wb') as f:
        f.write(data)


# read_bytes 以二进制读取许可证原文，避免非 UTF-8 文本在收集阶段被改写。
def read_bytes(path):
    """读取文件字节；许可证文件不强制按 UTF-8 解码，以免损坏原文。"""
    with open(path, 'rb') as f:
        return f.read()


# license_files 查找组件根目录下的 LICENSE、COPYING 和 NOTICE 文件。
def license_files(directory):
    """返回目录根部常见的许可证、版权和声明文件。"""
    if not os.path.isdir(directory):
        return []
    out = []
    for name in os.listdir(directory):
        upper = name.upper()
        if upper.startswith(("LICENSE", "LICENCE", "COPYING", "NOTICE")):
            path = os.path.join(directory, name)
            if os.path.isfile(path):
                out.append(path)
    return sorted(out)


# combine_license_text 合并同一组件的多份声明，并保留每份原文的文件名。
def combine_license_text(files):
    """合并同一组件根目录下的 LICENSE/NOTICE 文件，并保留各自文件名。"""
    chunks = []
    for path in files:
        heading = f"===== {os.path.basename(path)} =====\n".encode()
        chunks.append(heading + read_bytes(path).rstrip(b"\r\n"))
    return b"\n\n".join(chunks).rstrip() + b"\n"


# detect_license 优先采用包声明的 SPDX 标识，没有声明时从原文识别常见许可证。
def detect_license(text, declared=""):
    """根据 SPDX 字段或许可原文识别常见许可证，无法判断时保留原始声明。"""
    if declared and declared not in ("UNLICENSED", "SEE LICENSE IN LICENSE"):
        return declared
    head = text[:12000]
    if "Apache License" in head:
        return "Apache-2.0"
    if "Mozilla Public License" in head:
        return "MPL-2.0"
    if "Permission is hereby granted" in head or "MIT License" in head:
        return "MIT"
    if "Redistribution and use in source and binary forms" in head:
        if "Neither the name" in head or "names of its contributors" in head:
            return "BSD-3-Clause"
        return "BSD-2-Clause"
    if "Permission to use, copy, modify, and/or distribute" in head:
        return "ISC"
    return "见原文"


# safe_name 生成同时适用于 Windows 和 Linux 的许可证文件名。
def safe_name(prefix, name, version):
    """生成跨 Windows/Linux 都安全且能定位组件版本的许可证文件名。"""
    raw = re.sub(r"[^A-Za-z0-9._-]", "_", f"{prefix}{name}-{version}")
    return raw + ".txt"


# append_record 保存许可证元数据；只有找到原文时才写入对应的文本文件。
def append_record(records, source, name, version, declared, files, safe):
    """写入一份组件的许可证原文；没有原文时仍保留声明，绝不静默跳过。"""
    text = combine_license_text(files) if files else b""
    relative = ""
    if text:
        write_bytes(os.path.join(OUT, safe), text)
        relative = "licenses/" + safe
    decoded = text.decode("utf-8", "ignore") if text else ""
    records.append([source, name, version, detect_license(decoded, declared), relative])

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, 'static', 'licenses')
os.makedirs(OUT, exist_ok=True)
# 零删除：同名文件直接覆盖写，不做目录清理（环境对累计删除次数有限制）

records = []
SERVER = os.path.join(ROOT, 'server')
WEB = os.path.join(ROOT, 'web')
MC = subprocess.check_output(['go', 'env', 'GOMODCACHE'], cwd=SERVER).decode().strip()
modlist = subprocess.check_output(['go', 'list', '-m', 'all'], cwd=SERVER).decode().splitlines()[1:]

for line in modlist:
    parts = line.split()
    if len(parts) < 2:
        continue
    name, ver = parts[0], parts[1]
    d = os.path.join(MC, f'{name}@{ver}')
    if not os.path.isdir(d):
        # 仅被依赖图引用、本轮尚未解压的模块，让 Go 按当前模块版本补下载。
        info = json.loads(subprocess.check_output(
            ['go', 'mod', 'download', '-json', f'{name}@{ver}'], cwd=SERVER
        ))
        d = info.get('Dir', d)
    files = license_files(d)
    append_record(records, 'Go', name, ver, '', files, safe_name('', name, ver))

# package-lock 的 packages 字段包含运行时与构建期的完整传递依赖闭包。
# 有些仅适用于其它操作系统的可选二进制包未安装，仍保留其 SPDX 声明，
# 并在“原文”列留空，避免扫描结果假装覆盖了实际不存在的文件。
lock_path = os.path.join(WEB, 'package-lock.json')
with open(lock_path, encoding='utf-8') as f:
    lock = json.load(f)
for rel_path, package in sorted(lock.get('packages', {}).items()):
    if not rel_path or package.get('link'):
        continue
    package_dir = os.path.join(WEB, rel_path.replace('/', os.sep))
    package_json = os.path.join(package_dir, 'package.json')
    local = {}
    if os.path.isfile(package_json):
        try:
            with open(package_json, encoding='utf-8') as f:
                local = json.load(f)
        except (OSError, json.JSONDecodeError):
            local = {}
    name = package.get('name') or local.get('name') or rel_path.removeprefix('node_modules/')
    ver = package.get('version') or local.get('version') or ''
    declared = package.get('license') or local.get('license') or ''
    files = license_files(package_dir)
    append_record(records, 'npm', name, ver, declared, files, safe_name('npm-', name, ver))

records.append(['data', 'tessdata_fast / chi_sim.traineddata.gz', '4.0.0_fast', 'Apache-2.0', 'licenses/APACHE-2.0.txt'])

for fname, url in [
    ('APACHE-2.0.txt', 'https://www.apache.org/licenses/LICENSE-2.0.txt'),
    ('MPL-2.0.txt', 'https://www.mozilla.org/media/MPL/2.0/index.f75d2927d3c1.txt'),
]:
    try:
        txt = urllib.request.urlopen(url, timeout=25).read().decode('utf-8', 'ignore')
        write_bytes(os.path.join(OUT, fname), txt.encode('utf-8'))
    except Exception as e:
        print('警告：许可证全文下载失败', fname, e)

with open(os.path.join(OUT, 'index.json'), 'w', encoding='utf-8') as f:
    json.dump(records, f, ensure_ascii=False, indent=2)

npm_total = sum(1 for r in records if r[0] == 'npm')
npm_missing = sum(1 for r in records if r[0] == 'npm' and not r[4])
go_total = sum(1 for r in records if r[0] == 'Go')
go_missing = sum(1 for r in records if r[0] == 'Go' and not r[4])
print(
    f'许可证收集完成：{len(records)} 项 -> {OUT} '
    f'(Go {go_total}，npm {npm_total}；'
    f'无原文 Go {go_missing}，npm {npm_missing})'
)
