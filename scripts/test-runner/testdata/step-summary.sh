#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/../../.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export STEP_REPORTS="$work"
git init -q "$work/repo"
git -C "$work/repo" -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgSign=false -c core.hooksPath=/dev/null commit -q --allow-empty -m fixture
mkdir "$work/repo/scripts"
cp "$root"/scripts/{test,candidate-lock}.sh "$work/repo/scripts/"
touch "$work/repo/scripts/"{testenv.sh,testenv.Dockerfile,web-check.sh}

cat > "$work/go" <<'TOOL'
#!/bin/bash
case "$1" in
  build) cp "$0" "$3" ;;
  plan) printf 'pkg\tfixture/pkg\0web\t1\0' ;;
  integration) echo fixture/pkg ;;
  test)
    if [[ " $* " == *' -short '* ]]; then echo unit; else echo integration-sqlite; [ ! -e "$STEP_REPORTS/test-fails" ]; fi ;;
  skips)
    report="$STEP_REPORTS/$(cat "${!#}")"
    [ -f "$report" ] || exit 1
    cat "$report" || exit 1
    [ ! -e "$report.red" ] ;;
  *) exit 2 ;;
esac
TOOL
printf '#!/bin/sh\nif [ "$1" = run ]; then echo integration-postgres; fi\n' > "$work/docker"
chmod +x "$work/go" "$work/docker"

check_summary() {
  local status=0
  PATH="$work:$PATH" TMPDIR="$work" MORNING_TEST_POSTGRES_DSN='' \
    bash "$work/repo/scripts/test.sh" dev HEAD --postgres --race </dev/null > "$work/output" || status=$?
  sed -n '/^Step summary /,/^Wall time:/p' "$work/output" | sed '1d;$d' | tee "$work/summary"
  if [ "$status" -ne "$1" ]; then echo "dev exited $status, want $1" >&2; return 1; fi
  grep -Eq '^unit: exit=[01] wall=[0-9]+s$' "$work/output"
  grep -Fxq 'fail: 0' "$work/output"
  diff -u - <(sed -E "s/ wall=[0-9]+s/ wall=Ns/; s|$work/morning-test\\.[^/]+/|<WORK>/|" "$work/summary")
}

printf '%s\n' 'fail: 0' 'over-budget: 1.250s fixture/pkg TestSlow (pass)' 'over-budget total: 1' > "$work/unit"
touch "$work/unit.red" "$work/integration-postgres.red"
printf '%s\n' 'fail: 2' 'fail pkg fixture/pkg TestValue: (no output)' 'fail pkg fixture/pkg TestValue/nested: got 1, want 2' \
  'over-budget: 5.750s fixture/pkg TestValue (fail)' 'over-budget total: 1' > "$work/integration-sqlite"
touch "$work/test-fails"
for report in missing partial; do
  if [ "$report" = partial ]; then echo 'fail: 0' > "$work/integration-postgres"; fi
  check_summary 1 <<'EXPECTED'
unit: exit=1 wall=Ns fail=0 over-budget=1
  over-budget: 1.250s fixture/pkg TestSlow (pass)
  log: <WORK>/1-unit.jsonl
integration-sqlite: exit=1 wall=Ns fail=2 over-budget=1
  fail pkg fixture/pkg TestValue: (no output)
  fail pkg fixture/pkg TestValue/nested: got 1, want 2
  over-budget: 5.750s fixture/pkg TestValue (fail)
  log: <WORK>/2-integration-sqlite.jsonl
integration-postgres: exit=1 wall=Ns fail=unknown over-budget=unknown
  log: <WORK>/3-integration-postgres.jsonl
web: exit=0 wall=Ns
EXPECTED
done

rm "$work"/*.red "$work/test-fails"
for label in unit integration-sqlite integration-postgres; do
  printf 'fail: 0\nover-budget total: 0\nslowest packages:\npackage-time: 0.010s fixture/pkg (pass)\n' > "$work/$label"
done
check_summary 0 <<'EXPECTED'
unit: exit=0 wall=Ns fail=0 over-budget=0
integration-sqlite: exit=0 wall=Ns fail=0 over-budget=0
integration-postgres: exit=0 wall=Ns fail=0 over-budget=0
web: exit=0 wall=Ns
EXPECTED

printf '#!/usr/bin/env bash\nexit 1\n' > "$work/repo/scripts/web-check.sh"
check_summary 1 <<'EXPECTED'
unit: exit=0 wall=Ns fail=0 over-budget=0
integration-sqlite: exit=0 wall=Ns fail=0 over-budget=0
integration-postgres: exit=0 wall=Ns fail=0 over-budget=0
web: exit=1 wall=Ns
  log: <WORK>/4-web.log
EXPECTED
