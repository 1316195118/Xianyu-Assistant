#!/usr/bin/env python3
"""检查命名函数的中文维护注释质量。

覆盖 Go、Vue/JavaScript 与 Python 工具脚本中的命名函数。检查目标是「注释是否
提供了名字之外的信息」，而不是「每个函数都凑一行注释」：

- 禁止模板化注释（例如 `// two 处理two相关逻辑。`），这类文字由名词堆叠而成，
  既没有解释行为，还会掩盖真正需要说明的分支。
- Go 导出的函数、以及函数体超过 8 行的命名函数必须有紧邻的中文注释。
- 只做取值、格式化、判空的短小辅助函数由函数名自解释，不强制注释，避免噪音。

用法：`python tools/audit_function_comments.py`，正常退出码为 0。
"""
from __future__ import annotations

import re
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
HAN = re.compile(r"[\u3400-\u9fff]")

GO_FUNC = re.compile(r"^func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)\s*\(")
PY_FUNC = re.compile(r"^(\s*)(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(")
JS_FUNC = re.compile(r"^(\s*)(?:export\s+)?(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\s*\(")
JS_ARROW = re.compile(
    r"^(\s*)(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*"
    r"(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*=>"
)
# api.js 用对象方法声明接口，缩进固定为两空格。
API_METHOD = re.compile(r"^(\s{2})([A-Za-z_$][\w$]*)\s*\(")
# 控制流与关键字也会命中方法形状，必须先排除。
JS_KEYWORDS = {
    "if", "for", "while", "switch", "catch", "return", "else", "do", "try",
    "function", "const", "let", "var", "new", "await", "typeof", "delete",
}

# 模板化注释：名词直译后统一拼上「相关逻辑」，不含任何行为信息。
TEMPLATE_COMMENT = re.compile(r"(处理|执行|获取|读取|加载|设置|判断|检查|计算|更新|生成|构建)"
                              r"[^。]{0,40}?相关逻辑。\s*$")
# 只重复函数名、没有补充信息的注释。
NAME_ONLY = re.compile(r"^(?:该函数|此函数|函数)?\s*(?:负责)?\s*[A-Za-z_$][\w$]*\s*$")

# 这类注释只允许出现在导出函数或较长函数上。
BODY_LINE_LIMIT = 8


def source_files() -> list[Path]:
    """列出需要检查注释的源码文件，跳过依赖与构建产物。"""
    files: list[Path] = []
    files.extend((ROOT / "server").rglob("*.go"))
    files.extend((ROOT / "web" / "src").rglob("*.js"))
    files.extend((ROOT / "web" / "src").rglob("*.vue"))
    files.extend((ROOT / "tools").glob("*.py"))
    files.extend((ROOT / "tools").glob("*.mjs"))
    return sorted(p for p in files if "node_modules" not in p.parts and "webroot" not in p.parts)


def detect_function(path: Path, line: str) -> tuple[str, int, bool] | None:
    """识别一行声明的命名函数，返回名称、缩进宽度与是否导出。"""
    if path.suffix == ".go":
        match = GO_FUNC.match(line)
        if not match:
            return None
        name = match.group(1)
        return name, 0, name[:1].isupper()
    for pattern in (PY_FUNC, JS_FUNC, JS_ARROW):
        match = pattern.match(line)
        if match:
            name = match.group(2)
            exported = line.lstrip().startswith("export")
            return name, len(match.group(1)), exported
    if path.name == "api.js" and path.suffix == ".js":
        match = API_METHOD.match(line)
        if match and match.group(2) not in JS_KEYWORDS:
            return match.group(2), len(match.group(1)), True
    return None


def strip_code_noise(line: str) -> str:
    """去掉行内注释与字符串字面量，避免其中的括号干扰花括号计数。"""
    line = re.sub(r"//.*$", "", line)
    line = re.sub(r"(?<!\\)\"(?:\\.|[^\"\\])*\"", '""', line)
    line = re.sub(r"(?<!\\)'(?:\\.|[^'\\])*'", "''", line)
    line = re.sub(r"`[^`]*`", "``", line)
    return line


def body_lines(lines: list[str], start: int) -> int:
    """按花括号配对估算函数体行数；无花括号的单表达式函数按一行计。"""
    depth = 0
    opened = False
    for end in range(start, len(lines)):
        code = strip_code_noise(lines[end])
        if end == start and "{" not in code:
            return 1
        depth += code.count("{")
        depth -= code.count("}")
        if depth > 0:
            opened = True
        elif opened and depth == 0:
            return end - start + 1
    return len(lines) - start


def preceding_comment(lines: list[str], index: int) -> tuple[str, bool]:
    """返回函数上方紧邻的注释文本与是否包含中文。"""
    collected: list[str] = []
    j = index - 1
    while j >= 0 and not lines[j].strip():
        j -= 1
    while j >= 0:
        text = lines[j].strip()
        if text.startswith(("//", "#")):
            collected.append(text)
            j -= 1
            continue
        if text.endswith("*/"):
            collected.append(text)
            j -= 1
            while j >= 0:
                collected.append(lines[j].strip())
                if "/*" in lines[j]:
                    break
                j -= 1
        break
    joined = " ".join(reversed(collected))
    return joined, bool(HAN.search(joined))


def comment_text(line: str) -> str:
    """去掉注释符号，返回注释正文。"""
    text = line.strip()
    text = re.sub(r"^(?://+|#+|\*+)\s*", "", text)
    return text.strip()


def py_body_lines(lines: list[str], start: int, indent: int) -> int:
    """按缩进计算 Python 函数体行数。"""
    end = start + 1
    while end < len(lines):
        stripped = lines[end].strip()
        if stripped:
            current = len(lines[end]) - len(lines[end].lstrip())
            if current <= indent and not stripped.startswith("#"):
                break
        end += 1
    return end - start


def problem_for(path: Path, lines: list[str], index: int) -> str | None:
    """判断一个函数声明处的注释是否缺失或不合格，返回问题描述。"""
    info = detect_function(path, lines[index])
    if not info:
        return None
    name, indent, exported = info
    text, has_chinese = preceding_comment(lines, index)
    if path.suffix == ".py" and not text:
        # Python 允许用函数首行的文档字符串代替上方注释。
        head = " ".join(part.strip() for part in lines[index + 1:index + 3])
        if head.lstrip().startswith(('"""', "'''")):
            text, has_chinese = head, bool(HAN.search(head))
    if path.suffix == ".py":
        body = py_body_lines(lines, index, indent)
    else:
        body = body_lines(lines, index)
    needs_comment = exported or body > BODY_LINE_LIMIT

    if text:
        body_text = " ".join(comment_text(part) for part in text.split("*/") if part.strip())
        if TEMPLATE_COMMENT.search(body_text):
            return "模板化注释（名词堆叠，没有说明行为）"
        if NAME_ONLY.match(body_text.replace("。", "").strip()):
            return "注释只是重复函数名"
        if not has_chinese:
            return "注释不是中文，无法作为维护说明"
    if needs_comment and not text:
        return f"缺少中文注释（函数体 {body} 行/导出={str(exported).lower()}）"
    return None


def main() -> int:
    """扫描全部源码文件，报告注释缺失或质量问题。"""
    problems: list[tuple[Path, int, str, str]] = []
    for path in source_files():
        lines = path.read_text(encoding="utf-8").splitlines()
        for index, line in enumerate(lines):
            issue = problem_for(path, lines, index)
            if issue:
                info = detect_function(path, line)
                problems.append((path, index + 1, info[0] if info else "?", issue))
    for path, line_no, name, issue in problems:
        print(f"{path.relative_to(ROOT).as_posix()}:{line_no}: {name} —— {issue}")
    print(f"注释问题：{len(problems)}")
    return 1 if problems else 0


if __name__ == "__main__":
    raise SystemExit(main())
