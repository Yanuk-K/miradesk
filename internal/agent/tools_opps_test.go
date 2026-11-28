package agent

import "testing"

func TestCapWindowSize(t *testing.T) {
	cases := []struct{ limit, want int }{
		{1, 60}, {8, 64}, {36, 288}, {40, 300}, {500, 300},
	}
	for _, c := range cases {
		if got := capWindowSize(c.limit); got != c.want {
			t.Errorf("capWindowSize(%d) = %d, want %d", c.limit, got, c.want)
		}
	}
}
