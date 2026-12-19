package topology

import "testing"

func TestIsExternalHost(t *testing.T) {
	tests := []struct {
		host     string
		external bool
	}{
		{"", false},
		{"orders-api", false},
		{"localhost", false},
		{"127.0.0.1:8080", false},
		{"10.0.1.5:9000", false},
		{"172.16.0.1", false},
		{"172.17.0.2:8080", false},
		{"172.31.255.254", false},
		{"192.168.1.10", false},
		{"169.254.169.254", false},
		{"100.64.0.12", false},
		{"::1", false},
		{"[fd00::1]:8080", false},
		{"orders.shop.svc.cluster.local", false},
		{"db.internal", false},
		{"api.stripe.com", true},
		{"172.15.0.1", true},
		{"172.32.0.1", true},
		{"1.1.1.1", true},
	}
	for _, tc := range tests {
		if got := isExternalHost(tc.host); got != tc.external {
			t.Errorf("isExternalHost(%q) = %v, want %v", tc.host, got, tc.external)
		}
	}
}
