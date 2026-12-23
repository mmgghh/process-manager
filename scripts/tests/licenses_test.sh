#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo_root"

fail() {
  echo "licenses_test: $*" >&2
  exit 1
}

pass() {
  echo "licenses_test: PASS: $*"
}

[[ -x scripts/licenses.sh ]] || fail "scripts/licenses.sh missing or not executable"
[[ -f THIRD_PARTY_NOTICES.md ]] || fail "THIRD_PARTY_NOTICES.md missing"

# Committed notices must match generated output from go.mod/module cache.
bash scripts/licenses.sh --check
pass "committed THIRD_PARTY_NOTICES.md matches go.mod dependency licenses"

# Every go.mod require entry must appear with its version and an allowed license.
expected_modules=()
while IFS= read -r line; do
  [[ -n "$line" ]] && expected_modules+=("$line")
done < <(awk '
  /^require[[:space:]]*\(/ { inblock = 1; next }
  inblock && /^[[:space:]]*\)/ { inblock = 0; next }
  inblock {
    line = $0
    sub(/\/\/.*/, "", line)
    if (NF >= 2) { print $1 " " $2 }
    next
  }
  /^require[[:space:]]+/ {
    line = $0
    sub(/^require[[:space:]]+/, "", line)
    sub(/\/\/.*/, "", line)
    if (NF >= 2) { print $1 " " $2 }
  }
' go.mod)

[[ ${#expected_modules[@]} -gt 0 ]] || fail "no modules parsed from go.mod"
manifest_count="$(grep -c '^### ' THIRD_PARTY_NOTICES.md || true)"
[[ "$manifest_count" -eq "${#expected_modules[@]}" ]] ||
  fail "THIRD_PARTY_NOTICES.md has $manifest_count modules, expected ${#expected_modules[@]}"

tick='`'
for entry in "${expected_modules[@]}"; do
  read -r mod ver <<<"$entry"
  grep -Fq "### $mod $ver" THIRD_PARTY_NOTICES.md || fail "missing notice section for $mod $ver"
  grep -Fq "License: ${tick}" THIRD_PARTY_NOTICES.md || fail "missing license identifiers in notices"
done

allowed=0
while IFS= read -r license_id; do
  case "$license_id" in
    MIT|BSD-2-Clause|BSD-3-Clause|Apache-2.0|ISC) allowed=$((allowed + 1)) ;;
    *) fail "unexpected license identifier in notices: $license_id" ;;
  esac
done < <(awk -F"${tick}" '/^License: / { print $2 }' THIRD_PARTY_NOTICES.md)
[[ "$allowed" -eq "${#expected_modules[@]}" ]] ||
  fail "license identifier count $allowed != module count ${#expected_modules[@]}"

grep -Fq 'MIT License' THIRD_PARTY_NOTICES.md || fail "own MIT license text missing"
grep -Fq 'Copyright (c) 2026 Mohammad' THIRD_PARTY_NOTICES.md || fail "own copyright missing"
grep -Fq 'BPF object is embedded or linked' THIRD_PARTY_NOTICES.md ||
  fail "BPF license note missing"
grep -Fq 'docs/adr/0001-capture-backend.md' THIRD_PARTY_NOTICES.md ||
  fail "BPF note does not reference ADR 0001"
grep -Fq "License: ${tick}Apache-2.0${tick}" THIRD_PARTY_NOTICES.md || fail "Apache-2.0 dependency not collected"
grep -Fq "License: ${tick}BSD-2-Clause${tick}" THIRD_PARTY_NOTICES.md || fail "BSD-2-Clause dependency not collected"
grep -Fq "License: ${tick}BSD-3-Clause${tick}" THIRD_PARTY_NOTICES.md || fail "BSD-3-Clause dependency not collected"
grep -Fq "License: ${tick}MIT${tick}" THIRD_PARTY_NOTICES.md || fail "MIT dependency not collected"
pass "notices include all ${#expected_modules[@]} modules, allowed license types, MIT text, and BPF note"

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

write_mit_license() {
  cat >"$1" <<'EOF'
MIT License

Copyright (c) 2026 Fixture

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
EOF
}

make_vendor_fixture() {
  local root="$1"
  mkdir -p "$root/vendor/example.com/mit" "$root/vendor/example.com/isc"
  cat >"$root/go.mod" <<'EOF'
module example.com/fixture

go 1.26.0

require (
	example.com/mit v1.0.0
	example.com/isc v1.2.3 // indirect
)
EOF
  cat >"$root/LICENSE" <<'EOF'
MIT License

Copyright (c) 2026 Fixture Project

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
EOF
  cat >"$root/vendor/modules.txt" <<'EOF'
# example.com/mit v1.0.0
## explicit; go 1.26.0
example.com/mit
# example.com/isc v1.2.3
## explicit; go 1.26.0
example.com/isc
EOF
  write_mit_license "$root/vendor/example.com/mit/LICENSE"
  cat >"$root/vendor/example.com/isc/LICENSE" <<'EOF'
ISC License

Copyright (c) 2026 Fixture

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES WITH
REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF MERCHANTABILITY
AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY SPECIAL, DIRECT,
INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES WHATSOEVER RESULTING FROM
LOSS OF USE, DATA OR PROFITS, WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR
OTHER TORTIOUS ACTION, ARISING OUT OF OR IN CONNECTION WITH THE USE OR
PERFORMANCE OF THIS SOFTWARE.
EOF
}

vendor_fixture="$tmp_dir/vendor-fixture"
make_vendor_fixture "$vendor_fixture"
bash scripts/licenses.sh --write --root "$vendor_fixture" --modcache "$tmp_dir/unused-cache"
grep -Fq '### example.com/mit v1.0.0' "$vendor_fixture/THIRD_PARTY_NOTICES.md" ||
  fail "vendor fixture MIT notice missing"
grep -Fq '### example.com/isc v1.2.3' "$vendor_fixture/THIRD_PARTY_NOTICES.md" ||
  fail "vendor fixture ISC notice missing"
grep -Fq "License: ${tick}ISC${tick}" "$vendor_fixture/THIRD_PARTY_NOTICES.md" ||
  fail "ISC license not recognized"
bash scripts/licenses.sh --check --root "$vendor_fixture" --modcache "$tmp_dir/unused-cache"
pass "vendored fixture writes and checks notices without a module cache"

# Tampered committed notices must fail --check.
cp "$vendor_fixture/THIRD_PARTY_NOTICES.md" "$vendor_fixture/notices.orig"
printf '\nTAMPERED\n' >>"$vendor_fixture/THIRD_PARTY_NOTICES.md"
if bash scripts/licenses.sh --check --root "$vendor_fixture" --modcache "$tmp_dir/unused-cache" >"$tmp_dir/tamper.out" 2>&1; then
  fail "tampered vendor fixture notices passed --check"
fi
grep -Fq 'out of date' "$tmp_dir/tamper.out" || fail "tampered check did not explain mismatch"
mv "$vendor_fixture/notices.orig" "$vendor_fixture/THIRD_PARTY_NOTICES.md"
pass "tampered notices fail consistency check"

# Missing license in vendor must fail.
missing_fixture="$tmp_dir/missing-fixture"
make_vendor_fixture "$missing_fixture"
rm "$missing_fixture/vendor/example.com/mit/LICENSE"
if bash scripts/licenses.sh --write --root "$missing_fixture" --modcache "$tmp_dir/unused-cache" >"$tmp_dir/missing.out" 2>&1; then
  fail "missing vendor license unexpectedly passed"
fi
grep -Fq 'missing license file' "$tmp_dir/missing.out" || fail "missing license failure had unexpected diagnostic"
pass "missing license fixture fails"

# Unknown/disallowed license must fail.
unknown_fixture="$tmp_dir/unknown-fixture"
make_vendor_fixture "$unknown_fixture"
cat >"$unknown_fixture/vendor/example.com/mit/LICENSE" <<'EOF'
GNU GENERAL PUBLIC LICENSE
Version 3, 29 June 2007

This fixture text is not an allowlisted license.
EOF
if bash scripts/licenses.sh --write --root "$unknown_fixture" --modcache "$tmp_dir/unused-cache" >"$tmp_dir/unknown.out" 2>&1; then
  fail "unknown license unexpectedly passed"
fi
grep -Fq 'unknown or disallowed license' "$tmp_dir/unknown.out" ||
  fail "unknown license failure had unexpected diagnostic"
pass "unknown license fixture fails"

# Module-cache fallback fixture (including uppercase path escaping).
cache_fixture="$tmp_dir/cache-fixture"
cache_dir="$tmp_dir/modcache"
mkdir -p "$cache_fixture" "$cache_dir/example.com/!upper@v1.2.3"
cat >"$cache_fixture/go.mod" <<'EOF'
module example.com/cache-fixture

go 1.26.0

require example.com/Upper v1.2.3
EOF
cp "$vendor_fixture/LICENSE" "$cache_fixture/LICENSE"
write_mit_license "$cache_dir/example.com/!upper@v1.2.3/LICENSE"
bash scripts/licenses.sh --write --root "$cache_fixture" --modcache "$cache_dir"
grep -Fq '### example.com/Upper v1.2.3' "$cache_fixture/THIRD_PARTY_NOTICES.md" ||
  fail "module-cache fixture notice missing"
grep -Fq "License: ${tick}MIT${tick}" "$cache_fixture/THIRD_PARTY_NOTICES.md" ||
  fail "module-cache fixture license type missing"
bash scripts/licenses.sh --check --root "$cache_fixture" --modcache "$cache_dir"
rm "$cache_dir/example.com/!upper@v1.2.3/LICENSE"
if bash scripts/licenses.sh --write --root "$cache_fixture" --modcache "$cache_dir" >"$tmp_dir/cache-missing.out" 2>&1; then
  fail "missing module-cache license unexpectedly passed"
fi
grep -Fq 'missing license file' "$tmp_dir/cache-missing.out" ||
  fail "missing module-cache license had unexpected diagnostic"
pass "module-cache fallback and missing-license failure work"

# Vendor tree must contain every go.mod module; extra vendored module needs checks.
incomplete_fixture="$tmp_dir/incomplete-fixture"
make_vendor_fixture "$incomplete_fixture"
cat >"$incomplete_fixture/vendor/modules.txt" <<'EOF'
# example.com/mit v1.0.0
## explicit; go 1.26.0
example.com/mit
EOF
if bash scripts/licenses.sh --write --root "$incomplete_fixture" --modcache "$tmp_dir/unused-cache" >"$tmp_dir/incomplete.out" 2>&1; then
  fail "incomplete vendor modules.txt unexpectedly passed"
fi
grep -Fq 'missing go.mod module' "$tmp_dir/incomplete.out" ||
  fail "incomplete vendor failure had unexpected diagnostic"
pass "incomplete vendor tree fails"

echo "licenses_test: ALL PASS"
