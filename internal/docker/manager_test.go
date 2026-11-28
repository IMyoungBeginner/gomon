package docker

import "testing"

func TestSplitImageRef(t *testing.T) {
	cases := []struct {
		ref  string
		repo string
		tag  string
		ok   bool
	}{
		{"nginx", "nginx", "latest", true},
		{"nginx:1.27-alpine", "nginx", "1.27-alpine", true},
		{"louislam/uptime-kuma:1", "louislam/uptime-kuma", "1", true},
		{"localhost:5000/demo", "localhost:5000/demo", "latest", true},
		{"localhost:5000/demo:v2", "localhost:5000/demo", "v2", true},
		{"", "", "", false},
		{"nginx@sha256:abc", "", "", false},
		{"nginx:", "", "", false},
	}
	for _, c := range cases {
		repo, tag, err := splitImageRef(c.ref)
		if c.ok && err != nil {
			t.Errorf("%q: 期望成功，得到 %v", c.ref, err)
			continue
		}
		if !c.ok {
			if err == nil {
				t.Errorf("%q: 期望失败", c.ref)
			}
			continue
		}
		if repo != c.repo || tag != c.tag {
			t.Errorf("%q: 得到 %s:%s", c.ref, repo, tag)
		}
	}
}

func TestPullMessage(t *testing.T) {
	msg, errMsg := pullMessage([]byte(`{"status":"Downloading","progress":"12%","id":"a1"}`))
	if msg != "a1 Downloading 12%" || errMsg != "" {
		t.Fatalf("进度解析错误: %q %q", msg, errMsg)
	}
	if msg, _ := pullMessage([]byte(``)); msg != "" {
		t.Fatalf("空行应返回空串: %q", msg)
	}
	if _, errMsg := pullMessage([]byte(`{"error":"no such image"}`)); errMsg != "no such image" {
		t.Fatalf("错误解析失败: %q", errMsg)
	}
	if msg, _ := pullMessage([]byte(`not json`)); msg != "" {
		t.Fatalf("非法行应忽略: %q", msg)
	}
}
