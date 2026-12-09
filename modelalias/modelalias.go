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
)

// SetModel 返回把 body 顶层 model 字段的值替换为 model 后的字节。
//
// 以下情况原样返回 body（不改写、不报错）：
//   - body 的顶层不是一个合法的 JSON 对象（非法 JSON、数组、标量等）；
//   - body 没有顶层 model 字段；
//   - 顶层 model 的值不是字符串；
//   - 顶层出现重复 model 键时，只改写**最后一个**（与 json.Unmarshal 语义一致）。
//
// 重复键取最后一个是刻意为之：调用方解析 model 名用的也是 json.Unmarshal，
// 它在重复键时保留最后一个。若改写第一个，别名查找会命中最后一个的值、
// 被改写的却是第一个的值，上游仍看到旧名——改写等于不生效。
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
//   - 顶层出现重复 model 键时取**最后一个**（与 json.Unmarshal 语义一致）。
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
		if key != "model" {
			continue
		}
		// 值不是字符串（数字/null/对象/数组）时不改写。
		// 重复键时以最后一个为准：它才是 json.Unmarshal 保留的那个。
		if len(raw) == 0 || raw[0] != '"' {
			start, end, found = 0, 0, false
			continue
		}
		e := int(dec.InputOffset())
		s := e - len(raw)
		if s < 0 || e > len(body) {
			start, end, found = 0, 0, false
			continue
		}
		start, end, found = s, e, true
	}
	return start, end, found
}
