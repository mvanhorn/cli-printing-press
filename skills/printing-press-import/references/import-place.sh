#!/usr/bin/env bash
# import-place.sh — atomically move a staged CLI + its manuscripts into
# the internal library at ${PRINTING_PRESS_HOME:-$HOME/printing-press}/.
#
# Layout:
#   <staging>/                      (CLI files at root)
#   <staging>/.manuscripts/<run>/   (one or more run-id dirs)
#
# Lands as:
#   ${PRINTING_PRESS_HOME:-$HOME/printing-press}/library/<api-slug>/             (CLI files)
#   ${PRINTING_PRESS_HOME:-$HOME/printing-press}/manuscripts/<api-slug>/<run>/   (each run dir)
#
# Pre-existing targets are replaced, and restored if placing fails. Back them up
# with import-backup.sh before invoking this to keep them after a success.
#
# Usage:
#   import-place.sh <staging-dir> <api-slug>

set -euo pipefail

[[ $# -eq 2 ]] || { echo "usage: $0 <staging-dir> <api-slug>" >&2; exit 2; }

STAGING="$1"
API_SLUG="$2"

[[ -d "$STAGING" ]] || { echo "staging dir not found: $STAGING" >&2; exit 1; }

PRESS_HOME="${PRINTING_PRESS_HOME:-$HOME/printing-press}"
LIB_TARGET="$PRESS_HOME/library/$API_SLUG"
MAN_TARGET_ROOT="$PRESS_HOME/manuscripts/$API_SLUG"

# Move manuscripts out of the staging dir before placing the CLI. This
# keeps the CLI subtree clean (no .manuscripts/ inside the library dir).
MAN_STAGE="$STAGING/.manuscripts"

mkdir -p "$(dirname "$LIB_TARGET")"

# Set the existing copy aside until every move has succeeded. HOLD sits under
# PRESS_HOME so that moving things back is a rename on the same filesystem.
HOLD=$(mktemp -d "$PRESS_HOME/.import-hold.XXXXXX")
restore() {
  if [[ -d "$HOLD/manuscripts" ]]; then
    rm -rf "$MAN_TARGET_ROOT"
    mv "$HOLD/manuscripts" "$MAN_TARGET_ROOT"
  fi
  if [[ -d "$HOLD/library" ]]; then
    rm -rf "$LIB_TARGET"
    mv "$HOLD/library" "$LIB_TARGET"
  fi
  rm -rf "$HOLD/manuscripts.partial"
  rmdir "$HOLD"
}
trap restore EXIT

if [[ -d "$MAN_TARGET_ROOT" ]]; then
  # Rename after copying, so restore never sees a half-made copy.
  cp -pR "$MAN_TARGET_ROOT" "$HOLD/manuscripts.partial"
  mv "$HOLD/manuscripts.partial" "$HOLD/manuscripts"
fi
if [[ -d "$LIB_TARGET" ]]; then
  mv "$LIB_TARGET" "$HOLD/library"
fi

if [[ -d "$MAN_STAGE" ]]; then
  mkdir -p "$MAN_TARGET_ROOT"
  for run_dir in "$MAN_STAGE"/*/; do
    [[ -d "$run_dir" ]] || continue
    run_name=$(basename "$run_dir")
    run_target="$MAN_TARGET_ROOT/$run_name"
    rm -rf "$run_target"
    mv "$run_dir" "$run_target"
  done
  rmdir "$MAN_STAGE" 2>/dev/null || true
fi

# Now the staging dir contains only CLI files; move it into place.
mv "$STAGING" "$LIB_TARGET"
trap - EXIT
rm -rf "$HOLD"

echo "placed: $LIB_TARGET"
if [[ -d "$MAN_TARGET_ROOT" ]]; then
  echo "manuscripts: $MAN_TARGET_ROOT"
fi
