package driver

import "bytes"

// SplitTrailingField splits data, a JSON object whose last member is one of
// keys with an object or array value, into an object of the other members
// (head), the key and the value, without validating the value.
//
// ok is false when data is not in that shape: the last member is another key
// or a scalar, a key is escaped or written in another case, there is
// whitespace between the tokens, the value nests deeper than
// MaxFramedJSONDepth, or the brackets and quotes do not balance (a truncated
// value). Callers then decode data with encoding/json, as they did before.
// head is a new slice; value aliases data, with its capacity cut at its end.
//
// **値の中身は検査しない** (#4274)。配送と受信のジョブは、本文を最後の欄に置いて
// 書く (mkqdriver の framing の bodyJson、queue の appendActivityBody)。本文は
// 積む前に 1 度検査しているので、読むたびに encoding/json で全体を読み直すと、
// 日本語の 16KB の本文で 1 段あたり約 60µs かかる。ここでは引用符と括弧の対応
// だけを見る (文字列の中は引用符を bytes.IndexByte で探すので、日本語でも速い)。
//
// 対応は見るので、途中で切れた data や、本文の後ろに別の欄が続く data は
// encoding/json の側へ戻る (今と同じ結果か、同じ失敗になる)。対応が取れていて
// 文法だけが壊れた本文は、検査されずにそのまま渡る。Redis に書ける者は正しい形の
// ジョブを積めるので、守りの範囲は変わらない (docs/divergence/config.md)。
func SplitTrailingField(data []byte, keys ...string) (head []byte, key string, value []byte, ok bool) {
	if len(data) < 2 || data[0] != '{' || data[len(data)-1] != '}' {
		return nil, "", nil, false
	}
	i := 1
	for i < len(data) && data[i] == '"' {
		memberStart := i
		end, ok := skipJSONString(data, i)
		if !ok || end+1 >= len(data) || data[end+1] != ':' {
			return nil, "", nil, false
		}
		name := data[i+1 : end]
		i = end + 2
		if i >= len(data) {
			return nil, "", nil, false
		}
		if k, match := matchKey(name, keys); match {
			if data[i] != '{' && data[i] != '[' {
				return nil, "", nil, false
			}
			end, ok := skipJSONComposite(data, i)
			if !ok || end != len(data)-2 {
				return nil, "", nil, false
			}
			head = make([]byte, 0, memberStart+1)
			if memberStart == 1 {
				head = append(head, '{')
			} else {
				// memberStart-1 は直前の欄の区切りの ','。
				head = append(head, data[:memberStart-1]...)
			}
			head = append(head, '}')
			// capacity を切る。呼び出し側が append しても、data の後ろの '}' を
			// 書き換えない。
			return head, k, data[i : end+1 : end+1], true
		}
		end, ok = skipJSONValue(data, i)
		if !ok || end+1 >= len(data) || data[end+1] != ',' {
			return nil, "", nil, false
		}
		i = end + 2
	}
	return nil, "", nil, false
}

// matchKey reports which of keys name is, comparing the raw bytes.
func matchKey(name []byte, keys []string) (string, bool) {
	for _, k := range keys {
		if string(name) == k {
			return k, true
		}
	}
	return "", false
}

// skipJSONValue returns the index of the last byte of the value starting at
// data[i].
func skipJSONValue(data []byte, i int) (int, bool) {
	switch data[i] {
	case '"':
		return skipJSONString(data, i)
	case '{', '[':
		return skipJSONComposite(data, i)
	}
	// 数・true・false・null。区切りの手前までを値とし、中身は呼び出し側が
	// encoding/json で読む head に入るので、そこで検査される。
	j := i
	for j < len(data) && data[j] != ',' && data[j] != '}' && data[j] != ']' {
		switch data[j] {
		case '"', '{', '[', ' ', '\t', '\n', '\r':
			return 0, false
		}
		j++
	}
	if j == i || j == len(data) {
		return 0, false
	}
	return j - 1, true
}

// skipJSONString returns the index of the closing quote of the string whose
// opening quote is data[i].
func skipJSONString(data []byte, i int) (int, bool) {
	p := i + 1
	for {
		k := bytes.IndexByte(data[p:], '"')
		if k < 0 {
			return 0, false
		}
		q := p + k
		// 直前に続く '\' が奇数個なら、引用符はエスケープされている。
		n := 0
		for j := q - 1; j > i && data[j] == '\\'; j-- {
			n++
		}
		if n%2 == 0 {
			return q, true
		}
		p = q + 1
	}
}

// skipJSONComposite returns the index of the bracket closing the object or
// array that opens at data[i], within MaxFramedJSONDepth levels.
func skipJSONComposite(data []byte, i int) (int, bool) {
	var stack [MaxFramedJSONDepth]byte
	depth := 0
	for j := i; j < len(data); j++ {
		switch c := data[j]; c {
		case '"':
			end, ok := skipJSONString(data, j)
			if !ok {
				return 0, false
			}
			j = end
		case '{', '[':
			if depth == len(stack) {
				return 0, false
			}
			stack[depth] = c
			depth++
		case '}', ']':
			if depth == 0 || stack[depth-1] != c-2 {
				// '{' + 2 == '}'、'[' + 2 == ']'。
				return 0, false
			}
			depth--
			if depth == 0 {
				return j, true
			}
		}
	}
	return 0, false
}
