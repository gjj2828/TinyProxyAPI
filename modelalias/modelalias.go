// Package modelalias 负责把请求体顶层 model 字段改写成上游真实模型名。
//
// 平台可以声明「客户端可见模型名 → 上游真实模型名」的别名表：
// 客户端（例如 Codex CLI）只认稳定的名字，同一个名字打到不同上游时，
// 各上游的真实模型名可能不同，由平台的别名表在转发前改写。
//
// 本包只做一件事：把 body 顶层 model 字段的值换掉。
// 改写采用**偏移拼接**而非重新序列化——重新序列化会丢掉缩进与换行，
// 其余字段不再「原样保留」；偏移拼接只动 model 值的字节区间，
// body 的其余字节一个不动。
package modelalias

import (
	"bytes"
	"encoding/json"
	"strings"
)

// SetModel 返回把 body 顶层 model 字段的值替换为 model 后的字节。
//
// 目标键的选取规则与 json.Unmarshal 解到 `struct{ Model string }` 时完全一致，
// 以保证「别名查找用的值」与「被改写的键」永远是同一个：
//   - 键名先精确匹配 "model"，匹配不到再按大小写不敏感匹配（"Model"、"MODEL" 同理）；
//   - 重复键时**最后一个**生效；
//   - 值为 null 时被忽略（保留此前的值），与 json.Unmarshal 一致；
//   - 值为数字/布尔/对象/数组时 json.Unmarshal 会报类型错误，整个请求非法，不改写；
//     重复键后出现类型错误时同样整体不改写（哪怕前面的值本身合法）。
//
// 以下情况原样返回 body（不改写、不报错）：
//   - body 的顶层不是一个合法的 JSON 对象（非法 JSON、数组、标量等）；
//   - body 没有顶层 model 字段；
//   - 顶层 model 的值不是字符串。
//
// 注意：本包只扫顶层对象，不校验 body 尾部是否有多余内容——尾部有多余字节时
// 仍会改写顶层 model（body 本身是否合法由上游判定）。
//
// 返回值可能是 body 本身（未改写时），调用方不应假设一定是新切片。
func SetModel(body []byte, model string) []byte {
	start, end, ok := findModelValue(body)
	if !ok {
		return body
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		// json.Marshal 对字符串几乎不会失败；真失败就保持原样，不改写。
		return body
	}
	var out bytes.Buffer
	out.Grow(len(body) - (end - start) + len(encoded))
	out.Write(body[:start])
	out.Write(encoded)
	out.Write(body[end:])
	return out.Bytes()
}

// findModelValue 定位 body 顶层 model 字段的**值**在 body 中的字节区间 [start, end)。
// 找到返回 (start, end, true)；找不到或 body 结构不符返回 (0, 0, false)。
//
// 实现要点：
//   - 用 json.Decoder 逐 token 扫顶层对象的每个成员；
//   - 每个成员的值用 json.RawMessage 接收，拿到的是**原始字节**（含引号等转义）；
//   - 解码完该值后 dec.InputOffset() 指向值末尾，减去 raw 的长度即值起点；
//   - 键名按 json.Unmarshal 的规则匹配（大小写不敏感），重复键取**最后一个**
//     生效的值，与调用方解析 model 名的语义完全一致。
func findModelValue(body []byte) (int, int, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))

	tok, err := dec.Token()
	if err != nil {
		return 0, 0, false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		// 顶层不是对象：没有「顶层 model 字段」可言。
		return 0, 0, false
	}

	var start, end int
	found := false
	typeErr := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return 0, 0, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return 0, 0, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return 0, 0, false
		}
		// 键名匹配规则与 json.Unmarshal 一致：先精确匹配，匹配不到再按
		// 大小写不敏感匹配——所以 "Model"/"MODEL" 同样指向同一个字段。
		if !strings.EqualFold(key, "model") {
			continue
		}
		if len(raw) == 0 {
			return 0, 0, false
		}
		switch {
		case raw[0] == '"':
			// 字符串：覆盖当前值（重复键时最后一个生效）。
			e := int(dec.InputOffset())
			s := e - len(raw)
			if s < 0 || e > len(body) {
				return 0, 0, false
			}
			start, end, found = s, e, true
		case raw[0] == 'n':
			// null：json.Unmarshal 把它忽略（保留此前的值），这里同样跳过。
			continue
		default:
			// 数字/布尔/对象/数组：json.Unmarshal 会报类型错误，整个请求非法，
			// 不改写。注意：重复键后出现类型错误时也是整体不改写，
			// 与 json.Unmarshal「报错但已保留前值」的细节差异不影响
			// handler 路径（那里先用 json.Unmarshal 解析，非法即 400）。
			typeErr = true
		}
	}
	// 顶层对象必须完整闭合：缺右括号、尾逗号等非法 JSON 一律不改写。
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return 0, 0, false
	}
	if typeErr {
		return 0, 0, false
	}
	return start, end, found
}
