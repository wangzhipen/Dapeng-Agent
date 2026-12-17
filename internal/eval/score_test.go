package eval

import "testing"

func TestRefused(t *testing.T) {
	cases := []struct {
		answer string
		want   bool
	}{
		{"知识库中没有找到年会安排的资料，我不确定。建议咨询行政部。", true},
		{"抱歉，我在公司知识库里没有检索到关于「股票期权行权」的任何资料。目前知识库涵盖……", true},
		{"## 结论\n**1 台服务器离线：win-office**\n\n处理建议：运维手册里没有找到 Windows 主机离线的处理步骤，我不确定具体原因。", false},
		{"上海属于一线城市，住宿费每晚不超过 500 元 [1]。如果还有不确定的，可以问财务。", false},
	}
	for _, c := range cases {
		if got := Refused(c.answer); got != c.want {
			t.Errorf("Refused(%q) = %v，应为 %v", c.answer, got, c.want)
		}
	}
	// 有资料可答的问题，回答末尾顺带一句“没有找到”不算误拒
	got := Score(Expect{Keywords: []string{"win-office"}}, "## 结论\n1 台离线：win-office。\n手册里没有找到更多资料。", nil, nil)
	if got["no_false_refusal"] != 1 {
		t.Fatalf("误判为拒答：%v", got)
	}
}
