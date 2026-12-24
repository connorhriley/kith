package glob

import "testing"

func TestOverlapsAndMatch(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"src/a.ts", "src/a.ts", true},
		{"./src/a.ts", "src/a.ts", true},
		{"src/a.ts", "src/b.ts", false},
		{"src/a.ts", "src/**", true},
		{"src/deep/nested/a.ts", "src/**/*.ts", true},
		{"src/deep/nested/a.py", "src/**/*.ts", false},
		{"src/**/*.ts", "src/**/*.py", false},
		{"src/**/*.ts", "src/auth/**", true},
		{"src/*.{ts,tsx}", "src/app.tsx", true},
		{"src/*.{ts,tsx}", "src/app.css", false},
		{"symbol:src/a.ts#login", "symbol:src/a.ts#login", true},
		{"symbol:src/a.ts#login", "symbol:src/a.ts#logout", false},
		{"symbol:src/a.ts#login", "src/a.ts", true},
		{"symbol:src/a.ts#login", "src/**", true},
		{"symbol:src/a.ts#login", "src/b.ts", false},
		{"**", "anything/at/all.go", true},
	}
	for _, tc := range cases {
		if got := Overlaps(tc.a, tc.b); got != tc.want {
			t.Errorf("Overlaps(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := Overlaps(tc.b, tc.a); got != tc.want {
			t.Errorf("Overlaps(%q, %q) (symmetric) = %v, want %v", tc.b, tc.a, got, tc.want)
		}
	}
}
