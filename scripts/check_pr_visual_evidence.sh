#!/bin/sh
# Enforces rule F13 (.agents/rules/frontend.md & web/AGENTS.md):
# Any pull request that modifies frontend (`web/`, `internal/gateway/portal.go`)
# or site visuals (`scripts/gen_site.py`, `docs/*.html`, `docs/assets/**`, etc.)
# must embed matching Before and After screenshots in its PR description,
# and must not commit ad-hoc PR screenshot binaries onto `main`.
# A generated guide page (`docs/site-docs/**`, `docs/zh/site-docs/**`) that only
# follows its own Markdown source needs `N/A` and a reason instead of pictures.
# Rule F14: a change of pages or components also names its controls and a cold
# read under `## Design check`.

set -eu

FILES_PATH=""
BODY_PATH=""
AUTHOR="${PR_AUTHOR:-}"

while [ "$#" -gt 0 ]; do
	case "$1" in
	--files)
		FILES_PATH="$2"
		shift 2
		;;
	--body-file)
		BODY_PATH="$2"
		shift 2
		;;
	--author)
		AUTHOR="$2"
		shift 2
		;;
	*)
		echo "usage: $0 [--files <changed-files-list>] [--body-file <pr-body.md>] [--author <login>]" >&2
		exit 2
		;;
	esac
done

case "$AUTHOR" in
dependabot\[bot\] | app/dependabot)
	echo "visual-evidence: dependabot PR exempted."
	exit 0
	;;
esac

# "$@" becomes the range for git diff. It stays empty when only names are given.
if [ -n "$FILES_PATH" ]; then
	CHANGED="$(cat "$FILES_PATH")"
elif [ -n "${CHANGED_FILES:-}" ]; then
	CHANGED="$CHANGED_FILES"
elif [ -n "${BASE_SHA:-}" ] && [ -n "${HEAD_SHA:-}" ]; then
	set -- "$BASE_SHA" "$HEAD_SHA"
	CHANGED="$(git diff --name-only "$@")"
elif CHANGED="$(git diff --name-only origin/main...HEAD 2>/dev/null)"; then
	set -- origin/main...HEAD
else
	set -- HEAD
	CHANGED="$(git diff --name-only "$@")"
fi

changed() {
	printf "%s\n" "$CHANGED" | grep -Fxq -- "$1"
}

# Whether the Markdown source of a generated guide page changed too. The names
# follow DOCS_CATALOG in scripts/gen_site.py. A Chinese page without a Chinese
# source is generated from the English one.
source_changed() {
	slug="${1##*/}"
	slug="${slug%.html}"
	case "$1" in
	docs/site-docs/"$slug".html) ;;
	docs/zh/site-docs/"$slug".html)
		if changed "docs/guide/$slug.zh-CN.md" || changed "docs/$slug.zh-CN.md"; then return 0; fi
		;;
	*) return 1 ;;
	esac
	changed "docs/guide/$slug.md" || changed "docs/$slug.md"
}

VISUAL_TOUCHED=""
GUIDE_TOUCHED=""
MEDIA_TOUCHED=""
PAGES_TOUCHED=""
STRAY_IMAGES=""

OLD_IFS="$IFS"
IFS='
'
for path in $CHANGED; do
	[ -z "$path" ] && continue

	# Guard against committing ad-hoc PR screenshot blobs onto main instead of assets/ux-pr-screenshots.
	case "$path" in
	*.png | *.jpg | *.jpeg | *.webp | *.gif)
		case "$path" in
		web/public/* | docs/media/* | docs/assets/* | internal/gateway/webui/dist/*) ;;
		*)
			STRAY_IMAGES="${STRAY_IMAGES}  - ${path}
"
			;;
		esac
		;;
	esac

	# Classify whether this path alters user-visible frontend or site visuals.
	case "$path" in
	*.test.ts | *.test.tsx | *.spec.ts | *.spec.tsx | web/src/test/* | *.d.ts | *.md)
		continue
		;;
	web/index.html | web/public/* | web/src/* | internal/gateway/portal.go | \
		scripts/gen_site.py | docs/index.html | docs/zh/index.html | \
		docs/assets/*)
		VISUAL_TOUCHED="${VISUAL_TOUCHED}  - ${path}
"
		;;
	docs/site-docs/* | docs/zh/site-docs/*)
		if source_changed "$path"; then
			GUIDE_TOUCHED="${GUIDE_TOUCHED}  - ${path}
"
		else
			VISUAL_TOUCHED="${VISUAL_TOUCHED}  - ${path} (its Markdown source did not change)
"
		fi
		;;
	docs/media/*)
		MEDIA_TOUCHED="${MEDIA_TOUCHED}  - ${path}
"
		;;
	esac
	case "$path" in
	web/src/pages/*.tsx | web/src/components/*.tsx) PAGES_TOUCHED="${PAGES_TOUCHED}  - ${path}
" ;;
	esac
done
IFS="$OLD_IFS"

if [ -n "$STRAY_IMAGES" ]; then
	echo "visual-evidence: FAIL — binary screenshot/image files must be pushed to the 'assets/ux-pr-screenshots' branch, not committed onto main:" >&2
	printf "%s" "$STRAY_IMAGES" >&2
	exit 1
fi

# A guide page can also look different because of its Markdown: a picture, or the
# folded steps that switch the page to another layout.
if [ -n "$GUIDE_TOUCHED" ]; then
	VISUAL_TOUCHED="${VISUAL_TOUCHED}${MEDIA_TOUCHED}"
	if [ "$#" -gt 0 ]; then
		GUIDE_DIFF="$(git diff --no-color --no-ext-diff --text "$@" -- :/docs/site-docs :/docs/zh/site-docs)"
		if printf "%s\n" "$GUIDE_DIFF" | grep -Eiq '^[-+].*(<(img|picture|svg|video|iframe|style)[[:space:]/>]|<[^>]+[[:space:]]style=|<article class="docs-article)'; then
			VISUAL_TOUCHED="${VISUAL_TOUCHED}  - a picture, a style or the page layout in the generated guide pages
"
		fi
	fi
fi

TEXT_ONLY=""
if [ -z "$VISUAL_TOUCHED" ] && [ -n "$GUIDE_TOUCHED" ]; then
	TEXT_ONLY=1
	VISUAL_TOUCHED="$GUIDE_TOUCHED"
fi

if [ -z "$VISUAL_TOUCHED" ]; then
	echo "visual-evidence: OK — no frontend or site visual files changed."
	exit 0
fi

if [ -n "$BODY_PATH" ]; then
	BODY="$(cat "$BODY_PATH")"
else
	BODY="${PR_BODY:-}"
fi

if [ -z "$BODY" ]; then
	echo "visual-evidence: FAIL — frontend/site visual files changed, but PR description is empty." >&2
	printf "Changed visual files:\n%s" "$VISUAL_TOUCHED" >&2
	exit 1
fi

if ! printf "%s\n" "$BODY" | grep -qi "##[[:space:]]*Visual Evidence"; then
	echo "visual-evidence: FAIL — PR description is missing the '## Visual Evidence (Before & After)' section required by .agents/rules/frontend.md (F13)." >&2
	printf "Changed visual files:\n%s" "$VISUAL_TOUCHED" >&2
	exit 1
fi

# Strictly move-only PRs (pure file/code motion with zero UI difference) may pass when explicitly checked.
if printf "%s\n" "$BODY" | grep -Eq '^[[:space:]]*-[[:space:]]*\[[xX]\][[:space:]]*move-only\b'; then
	echo "visual-evidence: OK — move-only card explicitly declared with Visual Evidence section."
	exit 0
fi

# Extract only the Visual Evidence section (up to the next ## heading) and strip HTML comments.
SECTION="$(printf "%s\n" "$BODY" | awk '
	tolower($0) ~ /^##[[:space:]]+visual evidence/ { in_sec=1; next }
	in_sec && /^##[[:space:]]+/ { exit }
	in_sec { print }
' | perl -0777 -pe 's/<!--.*?-->//gs' 2>/dev/null || printf "%s\n" "$BODY")"

if [ -n "$TEXT_ONLY" ]; then
	REASON="$(printf "%s\n" "$SECTION" | awk '
		{ line = $0; gsub(/[`*_]/, "", line); sub(/^[[:space:]>-]+/, "", line) }
		on && line ~ /^\|/ { exit }
		on { printf "%s ", line; next }
		tolower(line) ~ /^n\/a/ { on = 1; printf "%s ", substr(line, 4) }
	' | sed 's/^[[:space:][:punct:]—–]*//; s/[[:space:]]*$//')"
	if [ "${#REASON}" -ge 10 ]; then
		echo "visual-evidence: OK — guide pages follow their Markdown source, no screenshots needed."
		[ "$#" -gt 0 ] || echo "visual-evidence: note — only file names were given, so pictures inside the Markdown were not looked for."
		exit 0
	fi
	if ! printf "%s\n" "$SECTION" | grep -Eqi '!\[|<img'; then
		echo "visual-evidence: FAIL — only the text of guide pages changed. Write 'N/A — <reason>' under '## Visual Evidence (Before & After)'; screenshots are not needed." >&2
		printf "Changed guide pages:\n%s" "$GUIDE_TOUCHED" >&2
		exit 1
	fi
fi

if ! printf "%s\n" "$SECTION" | grep -qi "before" || ! printf "%s\n" "$SECTION" | grep -qi "after"; then
	echo "visual-evidence: FAIL — '## Visual Evidence (Before & After)' must explicitly label both Before and After views." >&2
	printf "Changed visual files:\n%s" "$VISUAL_TOUCHED" >&2
	exit 1
fi

MD_IMGS="$(printf "%s\n" "$SECTION" | grep -Eo '!\[[^]]*\]\(https?://[^)[:space:]]+\)' | wc -l | tr -d ' ')"
HTML_IMGS="$(printf "%s\n" "$SECTION" | grep -Eoi '<img[^>]+src=["'\'']https?://[^"'\''[:space:]>]+' | wc -l | tr -d ' ')"
TOTAL_IMGS=$((MD_IMGS + HTML_IMGS))

if [ "$TOTAL_IMGS" -lt 2 ]; then
	echo "visual-evidence: FAIL — frontend/site visual changes require at least 2 embedded screenshot URLs (Before & After), found ${TOTAL_IMGS}." >&2
	echo "Archive screenshots on branch 'assets/ux-pr-screenshots' under 'pr-<number-or-slug>/' and embed both Before and After URLs." >&2
	printf "Changed visual files:\n%s" "$VISUAL_TOUCHED" >&2
	exit 1
fi

if [ -n "$PAGES_TOUCHED" ]; then
	# Comments go first, so that neither the text of the template nor a heading in
	# a comment counts.
	CHECK="$(printf "%s\n" "$BODY" | awk '
		{ s = s $0 "\n" }
		END {
			while ((a = index(s, "<!--")) > 0) {
				rest = substr(s, a + 4); b = index(rest, "-->")
				s = substr(s, 1, a - 1) (b ? substr(rest, b + 3) : "")
			}
			printf "%s", s
		}
	' | awk '
		tolower($0) ~ /^##[[:space:]]+design check/ { in_sec=1; next }
		in_sec && /^##[[:space:]]+/ { exit }
		in_sec { print }
	')"
	# One answer goes on until the next one starts, also over several lines.
	answer() {
		printf "%s\n" "$CHECK" | awk -v key="$1" '
			{
				line = $0; gsub(/[*_]/, "", line); sub(/^[[:space:]]*([-+#]+|[0-9]+[.)])?[[:space:]]*/, "", line); low = tolower(line)
				if (index(low, "cold read") == 1 || index(low, "new or moved controls") == 1) {
					on = index(low, key) == 1; if (on) line = substr(line, length(key) + 1)
				}
				if (on) printf "%s ", line
			}
		' | sed 's/^[[:space:]:.-]*//; s/[[:space:]]*$//'
	}
	CONTROLS="$(answer "new or moved controls")"
	READ="$(answer "cold read")"
	if [ "${#READ}" -lt 20 ] || [ "${#CONTROLS}" -lt 4 ]; then
		echo "visual-evidence: FAIL — '## Design check' must name the new or moved controls and a cold read by somebody who has seen only the pictures (F14, .agents/skills/console-design/SKILL.md)." >&2
		printf "Changed pages and components:\n%s" "$PAGES_TOUCHED" >&2
		exit 1
	fi
fi

echo "visual-evidence: OK — found ${TOTAL_IMGS} embedded screenshot(s) with Before & After comparison."
