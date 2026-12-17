#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

GO_MODULES=(
  "services/accounts"
  "services/auth"
  "services/gateway"
  "services/notifications"
  "services/transactions"
  "shared"
  "tools/cli"
  "tools/halstead"
)

run_gofmt_check() {
  echo "=== [1/3] Проверка форматирования (gofmt) ==="
  local unformatted
  unformatted=$(find services shared tools tests -type f -name '*.go' \
    ! -path '*/pkg/gen/*' \
    ! -path '*/internal/mocks/*' \
    ! -name '*.pb.go' \
    ! -name '*.gen.go' \
    -print0 | xargs -0 gofmt -l)

  if [ -n "$unformatted" ]; then
    echo "ОШИБКА: Следующие файлы не отформатированы (запустите gofmt -w):"
    echo "$unformatted"
    return 1
  fi
  echo "gofmt: OK"
}

run_golangci_lint() {
  echo "=== [2/3] Проверка code style, типов и цикломатической сложности <= 10 (golangci-lint) ==="
  if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "ОШИБКА: golangci-lint не найден в PATH"
    return 1
  fi

  for mod in "${GO_MODULES[@]}"; do
    echo "  -> $mod"
    (cd "$ROOT/$mod" && golangci-lint run -c "$ROOT/.golangci.yml" ./...)
  done

  echo "  -> tests/e2e (tag: e2e)"
  (cd "$ROOT/tests/e2e" && golangci-lint run -c "$ROOT/.golangci.yml" --build-tags=e2e ./...)
  echo "golangci-lint: OK"
}

run_halstead() {
  echo "=== [3/3] Анализ сложности по Холстеду (Halstead Complexity) ==="
  mkdir -p "$ROOT/reports"
  go run ./tools/halstead -json "$ROOT/reports/halstead-report.json" services shared tools
  echo "Halstead report saved: reports/halstead-report.json"
}

MODE="${1:-all}"
case "$MODE" in
  lint)
    run_gofmt_check
    run_golangci_lint
    ;;
  halstead)
    run_halstead
    ;;
  all)
    run_gofmt_check
    run_golangci_lint
    run_halstead
    ;;
  *)
    echo "Usage: $0 [all|lint|halstead]"
    exit 2
    ;;
esac
