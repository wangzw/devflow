//go:build !l3test

package train

import speedhttp "github.com/vislake/speed/pkg/http"

// registerL3TestRoutes is a no-op in normal builds; the l3test build registers
// the test-only bulk burst route used by the L3 backpressure tests.
func registerL3TestRoutes(_ speedhttp.Endpoint, _ speedhttp.Spec, _ *Manager) {}
