#!/usr/bin/env bash
# census-engines.sh counts the code the five agent loops are made of.
#
# The harness work claims it removes more than it adds. That claim is only worth
# something if the before and after numbers are produced the same way, so the
# measurement is a script rather than a number somebody typed into an issue.
# Test files are left out: they are not the duplication under discussion and
# they move for their own reasons.
#
# Usage:
#   scripts/census-engines.sh            the table
#   scripts/census-engines.sh --json     the same numbers as JSON
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo"

as_json=0
[ "${1:-}" = "--json" ] && as_json=1

packages=(pkg/agent pkg/engine/cx pkg/engine/oi pkg/engine/kata pkg/engine/mini)
# The concerns each loop reimplements. Every one of these is a seam in the
# harness design, so a file named here is a file that should have exactly one
# copy when the work is done.
concerns=(governor prompt compact exec finishguard testguard)

# lines counts non-test Go under a path, or zero if nothing matches, so a
# package that has already been deleted reads as zero instead of an error.
lines() {
	local total=0 n
	while IFS= read -r f; do
		n=$(wc -l <"$f")
		total=$((total + n))
	done < <(find "$1" -name '*.go' ! -name '*_test.go' 2>/dev/null)
	echo "$total"
}

concern_lines() {
	local total=0 n
	while IFS= read -r f; do
		n=$(wc -l <"$f")
		total=$((total + n))
	done < <(find pkg/agent pkg/engine -name "$1.go" ! -name '*_test.go' 2>/dev/null)
	echo "$total"
}

concern_files() {
	find pkg/agent pkg/engine -name "$1.go" ! -name '*_test.go' 2>/dev/null | wc -l | tr -d ' '
}

if [ "$as_json" -eq 1 ]; then
	printf '{\n  "packages": {'
	sep=""
	for p in "${packages[@]}"; do
		printf '%s\n    "%s": %s' "$sep" "$p" "$(lines "$p")"
		sep=","
	done
	printf '\n  },\n  "concerns": {'
	sep=""
	for c in "${concerns[@]}"; do
		printf '%s\n    "%s": {"copies": %s, "lines": %s}' "$sep" "$c" "$(concern_files "$c")" "$(concern_lines "$c")"
		sep=","
	done
	printf '\n  },\n  "pkg_total": %s\n}\n' "$(lines pkg)"
	exit 0
fi

printf '%-18s %8s\n' package lines
engine_total=0
for p in "${packages[@]}"; do
	n="$(lines "$p")"
	engine_total=$((engine_total + n))
	printf '%-18s %8s\n' "$p" "$n"
done
printf '%-18s %8s\n' "engines total" "$engine_total"
echo

printf '%-18s %8s %8s\n' concern copies lines
for c in "${concerns[@]}"; do
	printf '%-18s %8s %8s\n' "$c" "$(concern_files "$c")" "$(concern_lines "$c")"
done
echo

printf '%-18s %8s\n' "pkg total" "$(lines pkg)"
