package paging

import "testing"

func TestClamp(t *testing.T) {
	cases := []struct{ n, def, want int }{
		{0, DefaultList, DefaultList},
		{-3, DefaultSearch, DefaultSearch},
		{7, DefaultList, 7},
		{Max, DefaultList, Max},
		{Max + 1, DefaultList, Max},
		{100000, DefaultRelated, Max},
	}
	for _, c := range cases {
		if got := Clamp(c.n, c.def); got != c.want {
			t.Errorf("Clamp(%d,%d) = %d, want %d", c.n, c.def, got, c.want)
		}
	}
}
