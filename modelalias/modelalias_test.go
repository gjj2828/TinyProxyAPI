// modelalias/modelalias_test.go
package modelalias

import (
	"bytes"
	"encoding/json"
	"testing"
)

// TestSetModel_ReplacesTopLevelModel 验证顶层 model 被替换，
// 其余字段的字节原样保留（含缩进、换行、含逗号的字符串值）。
func TestSetModel_ReplacesTopLevelModel(t *testing.T) {
	body := []byte("{\n  \"model\": \"deepseek-flash\",\n  \"stream\": true,\n  \"input\": [{\"role\": \"user\", \"content\": \"hi, there\"}],\n  \"note\": \"a, b\"\n}")
	got := SetModel(body, "deepseek-v4.1-flash-1017")

	want := "{\n  \"model\": \"deepseek-v4.1-flash-1017\",\n  \"stream\": true,\n  \"input\": [{\"role\": \"user\", \"content\": \"hi, there\"}],\n  \"note\": \"a, b\"\n}"
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_KeepsUnrelatedBytesUnchanged 验证除 model 值之外，
// body 的每一个字节都与原文一致（用「删掉 model 片段后与原文逐字节比对」的方式钉住）。
func TestSetModel_KeepsUnrelatedBytesUnchanged(t *testing.T) {
	body := []byte("{\n  \"model\" : \"old\" ,\n  \"x\": 1,\n  \"y\": [1, 2, 3]\n}")
	got := SetModel(body, "new")

	// got 去掉被替换的那段新值后，应当与 body 去掉旧值后完全一致
	gotStripped := bytes.Replace(got, []byte(`"new"`), []byte(`"old"`), 1)
	if !bytes.Equal(gotStripped, body) {
		t.Errorf("unrelated bytes changed:\n original: %q\n stripped: %q", string(body), string(gotStripped))
	}
}

// TestSetModel_LeavesNestedModelAlone 验证嵌套结构里的 model 字段不被改动。
func TestSetModel_LeavesNestedModelAlone(t *testing.T) {
	body := []byte(`{"model":"old","tools":[{"model":"nested-old"}]}`)
	got := SetModel(body, "new")

	if !bytes.Contains(got, []byte(`"model":"nested-old"`)) {
		t.Errorf("nested model must stay unchanged, got %q", string(got))
	}
	if !bytes.Contains(got, []byte(`"model":"new"`)) {
		t.Errorf("top-level model must be replaced, got %q", string(got))
	}
}

// TestSetModel_ReplacesLastDuplicate 验证顶层重复 model 键时替换**最后一个**。
//
// 语义必须与 json.Unmarshal 对齐：调用方解析 model 名用的就是 json.Unmarshal，
// 它在重复键时保留最后一个。若改写第一个，别名查找会命中最后一个的值、
// 被改写的却是第一个的值，上游仍看到旧名——改写等于不生效。
func TestSetModel_ReplacesLastDuplicate(t *testing.T) {
	body := []byte(`{"model":"first","model":"second"}`)
	got := SetModel(body, "new")

	want := `{"model":"first","model":"new"}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_DuplicateMatchesUnmarshal 验证重复 model 键时，
// 被改写的那个键的值与 json.Unmarshal 解析出来的 model 名一致——
// 这正是别名查找所用的值，两者必须指向同一个键。
func TestSetModel_DuplicateMatchesUnmarshal(t *testing.T) {
	body := []byte(`{"model":"first","model":"second"}`)

	var parsed struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if parsed.Model != "second" {
		t.Fatalf("precondition failed: json.Unmarshal model = %q, want %q", parsed.Model, "second")
	}

	got := SetModel(body, "upstream-name")

	var after struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(got, &after); err != nil {
		t.Fatalf("unmarshal of rewritten body failed: %v", err)
	}
	if after.Model != "upstream-name" {
		t.Errorf("effective model after rewrite = %q, want %q (got %q)", after.Model, "upstream-name", string(got))
	}
}

// TestSetModel_NullDuplicateKeepsPreviousValue 验证重复 model 键里后一个是 null 时，
// 改写的是前一个：json.Unmarshal 把 null 视为「无操作」，保留此前的值，
// 所以别名查找命中的正是前一个的值，被改写的也必须是它。
func TestSetModel_NullDuplicateKeepsPreviousValue(t *testing.T) {
	body := []byte(`{"model":"first","model":null}`)
	got := SetModel(body, "new")

	want := `{"model":"new","model":null}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_CaseInsensitiveKey 验证键名大小写不敏感时也能改写：
// json.Unmarshal 会把 "Model"/"MODEL" 也解到同一个字段，
// 别名查找命中的是它们，改写目标也必须是它们。
func TestSetModel_CaseInsensitiveKey(t *testing.T) {
	body := []byte(`{"Model":"old","x":1}`)
	got := SetModel(body, "new")

	want := `{"Model":"new","x":1}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_InvalidJSONLeftAlone 验证非法 JSON 一律不改写：
// 缺右括号、尾逗号、值类型错误都原样返回。
func TestSetModel_InvalidJSONLeftAlone(t *testing.T) {
	cases := []string{
		`{"model":"old"`,
		`{"model":"old",}`,
		`{"model":123,"model":"old"}`,
	}

	for _, body := range cases {
		got := SetModel([]byte(body), "new")
		if string(got) != body {
			t.Errorf("expected body unchanged %q, got %q", body, string(got))
		}
	}
}

// TestSetModel_NoOpCases 验证各种不满足改写条件的输入都原样返回。
func TestSetModel_NoOpCases(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "not-json", body: `not json at all`},
		{name: "empty", body: ``},
		{name: "array", body: `["model","old"]`},
		{name: "no-model-field", body: `{"stream":true}`},
		{name: "model-not-string", body: `{"model":123}`},
		{name: "model-null", body: `{"model":null}`},
		{name: "model-object", body: `{"model":{"id":"old"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SetModel([]byte(tc.body), "new")
			if string(got) != tc.body {
				t.Errorf("expected body unchanged %q, got %q", tc.body, string(got))
			}
		})
	}
}

// TestSetModel_EscapesNewValue 验证别名值里的引号被正确转义。
func TestSetModel_EscapesNewValue(t *testing.T) {
	body := []byte(`{"model":"old","x":1}`)
	got := SetModel(body, `we"ird`)

	want := `{"model":"we\"ird","x":1}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_OldValueWithEscapes 验证旧值本身带转义序列时，
// 偏移拼接仍精确命中整个值的字节区间（start = end - len(raw) 依赖
// raw 是含转义的原始字节长度，这是本包最关键的不变量）。
func TestSetModel_OldValueWithEscapes(t *testing.T) {
	body := []byte(`{"model":"a\"b\\c","x":1}`)
	got := SetModel(body, "new")

	want := `{"model":"new","x":1}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}
