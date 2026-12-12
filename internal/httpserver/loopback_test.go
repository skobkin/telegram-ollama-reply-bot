package httpserver

import (
	"slices"
	"testing"
)

func TestLoopbackAddrs(t *testing.T) {
	tests := []struct {
		listen string
		want   []string
	}{
		{":8080", []string{"127.0.0.1:8080"}},
		{"0.0.0.0:8080", []string{"127.0.0.1:8080"}},
		{"[::]:8080", []string{"[::1]:8080", "127.0.0.1:8080"}},
		{"[0:0:0:0:0:0:0:0]:8080", []string{"[::1]:8080", "127.0.0.1:8080"}},
		{"[::ffff:0.0.0.0]:8080", []string{"127.0.0.1:8080"}},
		{"127.0.0.1:9000", []string{"127.0.0.1:9000"}},
		{"[::1]:9000", []string{"[::1]:9000"}},
		{"localhost:8080", []string{"localhost:8080"}},
		{"10.0.0.5:8080", []string{"10.0.0.5:8080"}},
		{"bot.internal:80", []string{"bot.internal:80"}},
	}
	for _, tc := range tests {
		t.Run(tc.listen, func(t *testing.T) {
			got, err := LoopbackAddrs(tc.listen)
			if err != nil {
				t.Fatalf("LoopbackAddrs: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("LoopbackAddrs(%q) = %q, want %q", tc.listen, got, tc.want)
			}
		})
	}

	for _, listen := range []string{"8080", "", "[::]", "::1:80:90"} {
		if _, err := LoopbackAddrs(listen); err == nil {
			t.Errorf("LoopbackAddrs(%q): expected an error for a malformed address", listen)
		}
	}
}
