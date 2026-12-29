package glob

import "testing"

func TestLiteralNamesAreNotGlobs(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"app/[id]/page.tsx", "app/[id]/page.tsx", true},
		{"app/[id]/page.tsx", "app/[slug]/page.tsx", false},
		{"app/[id]/page.tsx", "app/i/page.tsx", false},
		{"app/**", "app/[id]/page.tsx", true},
		{"app/[id]/*.tsx", "app/[id]/page.tsx", true},
		{"app/[id]/*.tsx", "app/d/page.tsx", false},
		{"file:src/[id].ts", "src/[id].ts", true},
		{"file:src/a*.ts", "src/ab.ts", false},
		{"file:src/a*.ts", "file:src/a*.ts", true},
		{"file:src/a*.ts", "src/**", true},
		{"symbol:app/[id]/page.tsx#Page", "app/[id]/page.tsx", true},
		{"symbol:src/a.ts#f", "file:src/a.ts", true},
	}
	for _, tc := range cases {
		if got := Overlaps(tc.a, tc.b); got != tc.want {
			t.Errorf("Overlaps(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := Overlaps(tc.b, tc.a); got != tc.want {
			t.Errorf("Overlaps(%q, %q) = %v, want %v", tc.b, tc.a, got, tc.want)
		}
	}
}
