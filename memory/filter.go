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
