//go:build !testoauth

package auth_test

import "testing"

// TestOAuthAcceptanceRequiresTestOAuthBuildTag enforces docs/contracts/fake-oauth.md §1.1:
// running `go test ./...` without `-tags testoauth` must fail loudly rather than silently
// skipping AC-1..AC-9 and AC-46 acceptance tests.
func TestOAuthAcceptanceRequiresTestOAuthBuildTag(t *testing.T) {
	t.Fatal("AC-1..AC-9 与 AC-46 认证集成测试必须携带 -tags testoauth 运行 (go test -tags testoauth ./...),禁止静默跳过")
}
