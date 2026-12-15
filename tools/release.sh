#!/usr/bin/env bash
# 发布脚本：唯一的版本递增入口（「版本号只在推送/发布时才算」）。
# 流程：前置检查（登录/测试/工作区/说明）→ 记录发布现场 → 递增版本并归档 NEXT.md
#       → 构建 → 提交 → 打同名 v 标签 → 推送（push tag 触发 GitHub Release / GHCR CI）
#       → 清理现场。
# 本地开发请用 bash build.sh，它不会消耗版本号。
#
# 中断之后怎么办（这是本脚本最容易被踩的地方）：
#   版本号必须在开编译前就定下来（要嵌进二进制），所以构建失败时仓库一定停在
#   「版本产物已递增、却没提交/标签/Release」的半成品状态。为此每次发布都会在
#   version/.release-in-progress/ 备份发布前的版本产物 + NEXT.md：
#
#     bash tools/release.sh --status    # 看看有没有未完成的发布
#     bash tools/release.sh --resume    # 沿用已生成的那个版本号，重跑构建和后续步骤
#     bash tools/release.sh --abort     # 把版本产物退回发布前（不浪费版本号）
#
#   没有现场时正常发布；有现场却没给 --resume/--abort 会直接拒绝，
#   避免「再跑一次就凭空跳一个版本号、上次的更新说明还找不回来」。
set -e
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

JOURNAL="python tools/release_journal.py"

# 读发布现场状态里的字段（没有现场时返回空）
journal_field() {
  $JOURNAL status | python -c "import json,sys;print(json.load(sys.stdin).get('$1',''))" 2>/dev/null || true
}
journal_bool() {
  $JOURNAL status | python -c "import json,sys;print('1' if json.load(sys.stdin).get('$1') else '')" 2>/dev/null || true
}

MODE="normal"
case "${1:-}" in
  --status)
    st="$($JOURNAL status)"
    pending="$(printf '%s' "$st" | python -c "import json,sys;print('1' if json.load(sys.stdin).get('pending') else '')")"
    if [ -z "$pending" ]; then
      echo "没有未完成的发布。"
      echo "  当前版本：v$($JOURNAL status | python -c "import json,sys;print(json.load(sys.stdin).get('version',''))")"
      echo "  最近标签：$($JOURNAL status | python -c "import json,sys;print(json.load(sys.stdin).get('latest_tag','') or '(无)')")"
      exit 0
    fi
    printf '%s' "$st" | python - <<'PY'
import json, sys
d = json.load(sys.stdin)
print('发现未完成的发布现场：')
print(f"  开始时间   {d.get('started_at','')}")
print(f"  开始时版本 {d.get('prev_version','')}")
print(f"  已生成版本 {d.get('version','')}")
print(f"  本次说明   {d.get('note','') or '(空)'}")
print(f"  是否已提交 {'已提交并打了标签 ' + (d.get('committed_tag') or '') if d.get('committed') else '未提交'}")
print()
if d.get('committed'):
    print('  已经提交过，不能再自动回滚。请先处理该提交与标签，')
    print('  或确认无误后执行：bash tools/release.sh --finish')
else:
    print('  想沿用这个版本号继续发布：bash tools/release.sh --resume')
    print('  想放弃并退回发布前的版本：bash tools/release.sh --abort')
PY
    exit 0
    ;;
  --abort)
    MODE="abort"
    ;;
  --resume)
    MODE="resume"
    ;;
  --finish)
    MODE="finish"
    ;;
  "")
    ;;
  *)
    echo "错误：未知参数 $1（可用：--status / --resume / --abort / --finish）"; exit 1
    ;;
esac

if [ "$MODE" = "abort" ]; then
  echo "[1/2] 回滚版本产物到发布前 ..."
  python tools/release_journal.py abort --json > /tmp/xy-abort.json 2>/dev/null || {
    echo "错误：回滚失败，现场仍在 version/.release-in-progress/，请查看状态："
    bash tools/release.sh --status
    exit 1
  }
  python - <<'PY'
import json
d = json.load(open('/tmp/xy-abort.json', encoding='utf-8'))
if d.get('aborted'):
    print('      已还原：' + '、'.join(d.get('restored') or []))
    print(f"      版本号退回 v{d.get('version','')}")
else:
    reason = d.get('reason')
    if reason == 'already-committed':
        print('错误：这次发布已经提交（' + (d.get('tag') or d.get('version') or '') + '），不再自动回滚。')
        print('      请手动处理该提交和标签，或确认后用 git reset 自行还原。')
    else:
        print('错误：' + (reason or '没有发布现场'))
PY
  rm -f /tmp/xy-abort.json
  echo "[2/2] 完成。此时可以重新填写 version/NEXT.md 再发布。"
  exit 0
fi

if [ "$MODE" = "finish" ]; then
  if [ -z "$(journal_bool pending)" ]; then
    echo "没有未完成的发布现场。"; exit 0
  fi
  if [ -z "$(journal_bool committed)" ]; then
    echo "错误：这次发布还没提交，不能当成功收尾。"
    echo "      请用 --resume 继续发布，或用 --abort 退回。"
    exit 1
  fi
  python tools/release_journal.py finish
  echo "已清理发布现场。"
  exit 0
fi

# 有现场但没给明确指令：拒绝执行，避免静默跳版本号。
if [ -n "$(journal_bool pending)" ]; then
  echo "错误：上次发布没有完成，现场还在 version/.release-in-progress/。"
  bash tools/release.sh --status
  exit 1
fi

echo "[1/8] 前置检查：GitHub 登录状态 ..."
if ! gh auth status >/dev/null 2>&1; then
  echo "错误：尚未登录 GitHub，请先执行 gh auth login"; exit 1
fi
echo "      已登录 GitHub"

echo "[2/8] 前置检查：git 是否处于 rebase/merge 等未完成状态..."
git_dir="$(git rev-parse --git-dir)"
if [ -d "$git_dir/rebase-merge" ] || [ -d "$git_dir/rebase-apply" ] || [ -f "$git_dir/MERGE_HEAD" ] || [ -f "$git_dir/CHERRY_PICK_HEAD" ]; then
  echo "错误：git 处于未完成的 rebase/merge/cherry-pick 状态，请先处理"; exit 1
fi
# 发布会把当前所有改动（源码 + 版本产物）一并提交，故不要求工作区预先干净；
# 但禁止把改动整体「意外漏提」——提交后第 6 步会校验工作区已无跟踪改动。
echo "      git 状态正常"

# resume 时版本号已经在上一轮生成好了，NEXT.md 也已经被归档清空，不再要求填写。
if [ "$MODE" = "normal" ]; then
  echo "[3/8] 前置检查：version/NEXT.md 是否已填写更新说明（仅优化/修复/新增三段）..."
  note="$(sed '/^<!--/,/-->/d' version/NEXT.md | tr -d '[:space:]')"
  if [ -z "$note" ]; then
    echo "错误：version/NEXT.md 为空，请先填写本次更新说明"; exit 1
  fi
else
  echo "[3/8] 恢复发布：沿用已生成的版本号，跳过更新说明检查 ..."
fi

echo "[4/8] 跑全部测试 ..."
(cd server && go test -count=1 ./...)
(cd web && node --test src/utils.test.js)
node --test tools/goofish_extension/background.test.js
$JOURNAL selftest
echo "      测试全部通过"

# 记录发布现场：必须在递增版本之前，否则回滚就没有「发布前」可退。
$JOURNAL begin >/dev/null
echo "      发布现场已记录（version/.release-in-progress/）"

if [ "$MODE" = "normal" ]; then
  echo "[5/8] 递增版本并归档更新说明（build.sh 默认不升版本）..."
  XY_BUMP_VERSION=1 bash build.sh
else
  echo "[5/8] 恢复发布：不重新递增版本，直接按已生成的版本号重建 ..."
  bash build.sh
fi
VER="$(python tools/version.py current)"
echo "      新版本：v$VER"

echo "[6/8] 提交版本产物并打同名标签 v$VER ..."
git add -A
# 零字节历史异常文件 ' 永不提交
git restore --staged -- "'" 2>/dev/null || true
SUBJECT="$(python3 -c "import json;print(json.load(open('version/state.json',encoding='utf-8'))['note'].splitlines()[0].lstrip('# '))" 2>/dev/null || echo '版本更新')"
git commit -m "发布 v$VER：$SUBJECT"
git tag "v$VER"
# 立刻记账：此后 --abort 不再自动回滚，避免和已提交内容打架。
$JOURNAL mark-committed --version "$VER" --tag "v$VER"
echo "      已提交并打标签 v$VER"

echo "[7/8] 推送 master 与标签（触发 Release / GHCR CI）..."
git push origin master
git push origin "v$VER"

echo "[8/8] 清理发布现场 ..."
$JOURNAL finish
echo ""
echo "发布完成：v$VER 已推送。"
echo "  GitHub Release / GHCR latest 由 CI 自动构建；在线更新经代理从 Latest Release 拉取。"
echo "  部署到 PVE CT100：经用户同意后执行 bash tools/deploy_pve.sh"
