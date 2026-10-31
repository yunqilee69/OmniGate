#!/usr/bin/env bash
#
# sync-docs.sh — 把本仓 docs/ 同步到 cludix-doc 的 Omnigate 文档目录。
#
# 等价于 .github/workflows/sync-docs.yml 的本地版本，用于发布前预览或离线同步。
#
# Usage:
#   scripts/sync-docs.sh [--dry-run] [--build]
#
#   --dry-run   只展示会发生的改动，不写入 cludix-doc
#   --build     同步后运行 cludix-doc 的 check-doc-tags 与 build
#
# 环境变量:
#   CLUDIX_DOC_REPO   cludix-doc 仓库路径，默认 ../cludix-doc
#
# 同步内容:
#   docs/**                                           -> <cludix-doc>/docs/projects/omnigate/**
#   publish/cludix-doc/sidebars/projects/omnigate.ts  -> <cludix-doc>/sidebars/projects/omnigate.ts
#
# 目标目录是覆盖式同步：cludix-doc 中 docs/projects/omnigate/ 只应由本仓驱动。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TARGET="${CLUDIX_DOC_REPO:-$ROOT/../cludix-doc}"
DRY_RUN=0
BUILD=0

usage() {
  sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
}

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    --build) BUILD=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数: $arg" >&2; usage >&2; exit 2 ;;
  esac
done

if [ ! -d "$ROOT/docs" ]; then
  echo "错误：找不到 $ROOT/docs" >&2
  exit 1
fi

if [ ! -f "$ROOT/publish/cludix-doc/sidebars/projects/omnigate.ts" ]; then
  echo "错误：找不到侧边栏源文件 publish/cludix-doc/sidebars/projects/omnigate.ts" >&2
  exit 1
fi

if [ ! -f "$TARGET/sidebars/index.ts" ]; then
  echo "错误：$TARGET 不像是 cludix-doc 仓库（缺少 sidebars/index.ts）" >&2
  echo "请用 CLUDIX_DOC_REPO=/path/to/cludix-doc 指定路径" >&2
  exit 1
fi

DEST_DOCS="$TARGET/docs/projects/omnigate"
DEST_SIDEBAR="$TARGET/sidebars/projects/omnigate.ts"
RSYNC_FLAGS=(-a --delete --exclude='.DS_Store')
if [ "$DRY_RUN" -eq 1 ]; then
  RSYNC_FLAGS+=(--dry-run --itemize-changes)
fi

echo "源目录: $ROOT/docs"
echo "目标:   $DEST_DOCS"
echo "侧边栏: $DEST_SIDEBAR"
if [ "$DRY_RUN" -eq 1 ]; then
  echo "模式:   dry-run"
fi
echo

mkdir -p "$DEST_DOCS" "$(dirname "$DEST_SIDEBAR")"
rsync "${RSYNC_FLAGS[@]}" "$ROOT/docs/" "$DEST_DOCS/"
rsync "${RSYNC_FLAGS[@]}" "$ROOT/publish/cludix-doc/sidebars/projects/omnigate.ts" "$DEST_SIDEBAR"

if [ "$DRY_RUN" -eq 0 ]; then
  echo
  echo "同步完成。cludix-doc 中的改动："
  git -C "$TARGET" status --short -- docs/projects/omnigate sidebars/projects/omnigate.ts || true
  echo
  echo "下一步：cd $TARGET && git diff，确认后提交并推送。"
fi

if [ "$BUILD" -eq 1 ]; then
  if [ "$DRY_RUN" -eq 1 ]; then
    echo "--build 与 --dry-run 同时使用时跳过构建"
    exit 0
  fi
  echo
  echo "运行 cludix-doc 校验..."
  cd "$TARGET"
  if command -v pnpm >/dev/null 2>&1; then
    pnpm check-doc-tags
    pnpm build
  else
    npm run check-doc-tags
    npm run build
  fi
fi
