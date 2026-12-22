package canon

import "testing"

func TestEncode(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{Object{"b": 1, "a": []any{"x", int64(-2)}}, `{"a":["x",-2],"b":1}`},
		{"<&> ñ 🎵  ", "\"<&> ñ 🎵  \""},
		{"\"\\\n\r\t\b\f\x01\x1f\x7f", `"\"\\\n\r\t\b\f\u0001\u001f` + "\x7f\""},
		{Object{}, `{}`},
		{[]any{}, `[]`},
	}
	for _, c := range cases {
		if got := string(Encode(c.in)); got != c.want {
			t.Errorf("Encode(%#v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestEncodePanicsOnUnsupportedValues(t *testing.T) {
	for _, v := range []any{1.5, true, nil, "\xff"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Encode(%#v) did not panic", v)
				}
			}()
			Encode(v)
		}()
	}
}
