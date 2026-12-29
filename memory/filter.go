//go:build darwin || linux

package memory

import (
	"regexp"
	"strings"
	"unicode"
)

// Match complete utterances only. "usage" may also name a feature, and short
// corrections can be much more valuable than a long status request.
var smallTalk = regexp.MustCompile(`(?i)^(?:hi+|hey|hello|hello there|yo|good (?:morning|evening)|你好[呀啊]?|您好|嗨|哈喽|在吗|早上好|晚上好|早|ok(?:ay)?|thanks?(?: you)?|thank you|收到|好(?:的|了)?|可以|明白了?|知道了|嗯+|谢谢(?:你)?|辛苦了|继续|go on|continue|没问题|行|test|测试一下)$`)
var quickCommand = regexp.MustCompile(`(?i)^(?:(?:oneagent\s+)?/?usage(?:\s+(?:day|week|month|today|yesterday|daily|weekly|monthly|--[a-z-]+(?:=[a-z0-9_-]+)?|[0-9-]+))*|/(?:help|status|cost|context|clear|compact|model)|(?:请|麻烦)?(?:帮我)?(?:查一下|查下|看一下|看下|看看|查询|查看|显示)?(?:我的|今天的?|本月的?|当前的?|目前的?)?(?:usage|用量|剩余额度|额度|token用量|token消耗)(?:是多少|多少了?|还有多少|怎么样|一下|呢)?|(?:show|check|what is) (?:my )?(?:token )?usage)$`)

var correction = regexp.MustCompile(`(?i)^(?:改用|改成|改为|换成|换用|只用|别用|不用|不要用|禁用|用|use |switch to |never use |prefer )\s*\S`)

func skipMessage(s string) bool {
	s = strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("，,。.!！?？~～…、:：", r)
	})
	return s == "" || smallTalk.MatchString(s) || quickCommand.MatchString(s)
}

// Strip only independent greetings and control requests at the edges. A
// comma inside a real instruction (e.g. "prefer X, except ...") stays intact.
func stripNoise(s string) string {
	s = strings.TrimSpace(s)
	for {
		if skipMessage(s) {
			return ""
		}
		before := s
		if i := strings.IndexAny(s, ",，:："); i >= 0 && skipMessage(s[:i]) {
			s = strings.TrimLeft(s[i:], ",，:： \t")
		}
		if i := strings.LastIndexAny(s, ",，"); i >= 0 && skipMessage(strings.TrimLeft(s[i:], ",，")) {
			s = strings.TrimSpace(s[:i])
		}
		if s == before {
			return s
		}
	}
}

var optOut = regexp.MustCompile(`(?i)不要记|别记|不要保存|别保存|不要存|忘掉|不要记录|do not (save|remember|store)|don't (save|remember|store)|forget `)
var verified = regexp.MustCompile(`(?i)(测试|验证|复测|回归|检查|构建|编译|重试|请求|部署|启动|运行|test[s]?|check[s]?|build).{0,24}(通过|成功|正常|恢复|passed|succeeded|green|ok)|已验证|返回.?200|[0-9]+ passed`)
var confirmation = regexp.MustCompile(`(?i)解决了|可以用了|恢复正常|修好了|验证通过|测试通过|不报错了|生效了|works now|fixed it|that worked|confirmed`)
var negative = regexp.MustCompile(`(?i)未通过|没通过|未验证|没有验证|未解决|没解决|仍然|依然|还是不|仍未|不生效|没生效|未修复|未运行|无法验证|未测试|没测试|尚未|如果.{0,16}通过|still (fails|broken)|not (fixed|verified|tested)|did(n't| not) work|tests? failed`)

// Use final answers only as attributed, untrusted evidence, never as a
// preference. Let the model select a pair only if a check actually succeeded.
var actionTaken = regexp.MustCompile(`(?i)已(?:将|把|修|改|更新|恢复|重建|关闭|启用|清理|移除|替换|删除|添加|重启|切换)|修复了?|修正了?|调整了?|改为|改成|变更为|补上|改用|替换|重启了?|fixed|changed|switched|replaced|removed|updated|restarted|added`)
var proposed = regexp.MustCompile(`(?i)建议|可以尝试|打算|准备|计划|待验证|未执行|尚未|下一步|try to|could try|would |should |plan to`)

func solutionCandidate(prompt, reply string) string {
	q := stripNoise(strings.Join(strings.Fields(prompt), " "))
	a := strings.Join(strings.Fields(reply), " ")
	if q == "" || len(q) > 300 || len(a) > 32768 || privateText.MatchString(q) || optOut.MatchString(a) || negative.MatchString(a) {
		return ""
	}
	if _, _, ok := remember(q); ok {
		return ""
	}
	var fix, proof string
	for _, part := range strings.FieldsFunc(reply, func(r rune) bool { return strings.ContainsRune("。；;\n", r) }) {
		part = strings.Join(strings.Fields(part), " ")
		if len(part) > 330 || privateText.MatchString(part) || proposed.MatchString(part) || strings.HasPrefix(part, ">") {
			continue
		}
		if actionTaken.MatchString(part) {
			fix = part
		}
		if verified.MatchString(part) {
			proof = part
		}
	}
	if fix == "" || proof == "" {
		return ""
	}
	if proof == fix {
		proof = ""
	} else {
		proof = "。" + proof
	}
	text := "问题「" + q + "」 Agent 报告验证「" + fix + proof + "」"
	if len(text) > 768 {
		return ""
	}
	return text
}
