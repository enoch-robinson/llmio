package privacy

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Restrict ambiguous person and vehicle identifiers to explicitly labeled
// values. Never infer a person's identity from a generic JSON "name" field.
// Only checksum-backed codes may follow whitespace alone.
var labelledCN = regexp.MustCompile(`(?i)(?:(姓名|联系人|聯絡人|收件人|收货人|收貨人|车牌号?码?|車牌號?碼?)["']?[ \t]*[:：=][ \t]*|` +
	`(统一社会信用代码|統一社會信用代碼|\bUSCC)["']?(?:[ \t]*[:：=][ \t]*|[ \t]+))["']?([\p{Han}a-z0-9]{2,18})`)

var mainlandPlate = regexp.MustCompile(`^[京津沪渝冀豫云辽黑湘皖鲁新苏浙赣鄂桂甘晋蒙陕吉闽贵粤青藏川宁琼][A-HJ-NP-Z](?:[A-HJ-NP-Z0-9]{5}|[DF][A-HJ-NP-Z0-9]\d{4}|\d{5}[DF])$`)

// Form instructions, type declarations and team/department titles.
var nonPerson = regexp.MustCompile(`^(?:[请請待未需必可](?:填|选|選|输|輸|确|確|指|提|设|設|录|錄|审|審)|字符串$|字串$)|(?:中心|支持|支援|团队|團隊|小组|小組|客服|服务|服務)$`)
var hanName = regexp.MustCompile(`^\p{Han}{2,4}$`)

func (s *scanner) chineseIdentifiers(r *ruleScan, key string) {
	text := r.text
	if !s.indexed && len(text) <= 64 {
		v := strings.TrimSpace(text)
		if v != "" {
			a := strings.Index(text, v)
			s.chineseValue(r, strings.ToLower(key), a, a+len(v))
		}
	}
	if s.err != nil || len(text) < 12 {
		return
	}
	if (r.flags&flagUnicode == 0 || !has(text, "姓名", "联系人", "聯絡人", "收件人", "收货人", "收貨人", "车牌", "車牌", "信用代码", "信用代碼")) && !(len(text) >= 22 && r.hinted(&usccHint)) {
		return
	}
	remaining := 4097 - s.count
	pairs := labelledCN.FindAllStringSubmatchIndex(text, remaining)
	if len(pairs) >= remaining {
		s.err = Limit
		return
	}
	for _, pair := range pairs {
		a, b := pair[6], pair[7]
		if b < len(text) {
			c, _ := utf8.DecodeRuneInString(text[b:])
			if !strings.ContainsRune(" \t\r\n,，。.;；:：、）)]}】<>\"'”’|", c) {
				continue
			}
		}
		label := "uscc"
		if pair[2] >= 0 {
			label = text[pair[2]:pair[3]]
		}
		s.chineseValue(r, label, a, b)
		if s.err != nil {
			return
		}
	}
}

func (s *scanner) chineseValue(r *ruleScan, key string, a, b int) {
	v := r.text[a:b]
	signal := formatEvidence | labelEvidence
	var kind, rule string
	switch key {
	case "姓名", "真实姓名", "真實姓名", "联系人", "聯絡人", "收件人", "收货人", "收貨人", "real_name", "full_name":
		if !s.includesPersonal(r.policy, "PERSON") || !hanName.MatchString(v) || nonPerson.MatchString(v) || has(v, "请输入", "請輸入", "未填", "未知", "测试", "測試", "示例", "项目组", "項目組", "匿名", "不详", "不詳", "姓名", "公司", "部门", "部門") {
			return
		}
		kind, rule = "PERSON", "cn_name"
	case "车牌", "车牌号", "车牌号码", "車牌", "車牌號", "車牌號碼", "license_plate", "plate_number":
		if !mainlandPlate.MatchString(v) || !hasDigits(v, 1) {
			return
		}
		kind, rule = "PLATE", "cn_plate"
	case "统一社会信用代码", "統一社會信用代碼", "uscc", "unified_social_credit_code":
		if !validUSCC(v) {
			return
		}
		kind, rule = "USCC", "cn_uscc"
		signal |= checksumEvidence
	default:
		return
	}
	s.assess(r.policy, r.text, kind, rule, a, b, signal)
}

// GB 32100: the registration authority's six-digit area code occupies
// bytes 2..7. The check character makes the weighted sum zero modulo 31.
func validUSCC(v string) bool {
	const alphabet = "0123456789ABCDEFGHJKLMNPQRTUWXY"
	if len(v) != 18 || v[0] == '0' || v[1] == '0' {
		return false
	}
	sum, weight := 0, 1
	for i := range 17 {
		n := strings.IndexByte(alphabet, v[i])
		if n < 0 || i >= 2 && i < 8 && !decimal(v[i]) {
			return false
		}
		sum += n * weight
		weight = weight * 3 % 31
	}
	return v[17] == alphabet[(31-sum%31)%31]
}
