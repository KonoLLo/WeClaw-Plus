package messaging

import "testing"

func TestDetectSearchRequestSlashOnly(t *testing.T) {
	cases := []struct {
		text  string
		query string
		ok    bool
	}{
		{"/search 上海到北京的机票", "上海到北京的机票", true},
		{"/搜 茅台股价", "茅台股价", true},
		{"搜一下 今天的天气", "", false},
		{"帮我查一下明天会不会下雨", "", false},
		{"搜索 最新的显卡价格", "", false},
		{"search for golang release notes", "", false},
	}
	for _, c := range cases {
		q, ok := detectSearchRequest(c.text)
		if q != c.query || ok != c.ok {
			t.Errorf("detectSearchRequest(%q) = (%q,%v), want (%q,%v)", c.text, q, ok, c.query, c.ok)
		}
	}
}
