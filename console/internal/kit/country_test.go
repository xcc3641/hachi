package kit

import "testing"

func TestCountryFlag(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"JP", "🇯🇵"},
		{"jp", "🇯🇵"},
		{" us ", "🇺🇸"},
		{"CN", "🇨🇳"},
		{"GB", "🇬🇧"},
		{"DE", "🇩🇪"},
		{"TW", "🇹🇼"},
		{"XK", "🇽🇰"},
		{"", "🌐"},
		{"   ", "🌐"},
		{"unknown", "🌐"},
		{"UNKNOWN", "🌐"},
		{"XX", "🌐"},
		{"xx", "🌐"},
		{"ZZ", "🌐"},
		{"T1", "🌐"},
		{"(not set)", "🌐"},
		{"（未设置）", "🌐"},
		{"123", "🌐"},
		{"J", "🌐"},
		{"JPN", "🌐"},
		{"AA", "🌐"},
		{"QM", "🌐"},
		{"XA", "🌐"},
	}
	for _, tc := range cases {
		if got := CountryFlag(tc.in); got != tc.want {
			t.Errorf("CountryFlag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCountryNameAndLabel(t *testing.T) {
	nameCases := []struct {
		in, want string
	}{
		{"JP", "日本"},
		{"jp", "日本"},
		{"US", "美国"},
		{"CN", "中国"},
		{"XK", "XK"},
		{"FJ", "FJ"},
		{"", "未知"},
		{" ", "未知"},
		{"unknown", "未知"},
		{"XX", "未知"},
		{"T1", "Tor 网络"},
	}
	for _, tc := range nameCases {
		if got := CountryName(tc.in); got != tc.want {
			t.Errorf("CountryName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	labelCases := []struct {
		in, want string
	}{
		{"JP", "🇯🇵 日本"},
		{"us", "🇺🇸 美国"},
		{"XK", "🇽🇰 XK"},
		{"FJ", "🇫🇯 FJ"},
		{"", "🌐 未知"},
		{"unknown", "🌐 未知"},
		{"XX", "🌐 未知"},
		{"T1", "🌐 Tor 网络"},
	}
	for _, tc := range labelCases {
		if got := CountryLabel(tc.in); got != tc.want {
			t.Errorf("CountryLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	bdCases := []struct {
		in, want string
	}{
		{"$other", "其他"},
		{"其他", "其他"},
		{"(not set)", "🌐 未知"},
		{"（未设置）", "🌐 未知"},
		{"", "🌐 未知"},
		{"JP", "🇯🇵 日本"},
		{"XX", "🌐 未知"},
	}
	for _, tc := range bdCases {
		if got := CountryBreakdownLabel(tc.in); got != tc.want {
			t.Errorf("CountryBreakdownLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
