package server

import (
	"testing"
)

func TestChineseOutputSettingDefaultsOnAndPersists(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	pg := s.m.pg
	if _, err := pg.Exec(`DELETE FROM settings WHERE key=$1`, settingChineseOutput); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, settingChineseOutput) })

	if got := s.settingsPayload()["chinese_output_enabled"]; got != true {
		t.Fatalf("chinese_output_enabled default = %v, want true", got)
	}
	if r := request("PUT", "/api/settings", `{"chinese_output_enabled":false}`); r.Code != 200 {
		t.Fatalf("disable chinese output: %d %s", r.Code, r.Body.String())
	}
	if pg.GetBool(settingChineseOutput, defaultChineseOutput) {
		t.Fatal("chinese_output_enabled=false was not persisted")
	}
	if got := s.settingsPayload()["chinese_output_enabled"]; got != false {
		t.Fatalf("payload after disable = %v, want false", got)
	}
	if r := request("PUT", "/api/settings", `{"chinese_output_enabled":true}`); r.Code != 200 {
		t.Fatalf("enable chinese output: %d %s", r.Code, r.Body.String())
	}
	if !pg.GetBool(settingChineseOutput, defaultChineseOutput) {
		t.Fatal("chinese_output_enabled=true was not persisted")
	}
	// 其它设置写入不得意外重置本开关。
	if r := request("PUT", "/api/settings", `{"task_auto_title_enabled":false}`); r.Code != 200 {
		t.Fatalf("unrelated settings write: %d %s", r.Code, r.Body.String())
	}
	if !pg.GetBool(settingChineseOutput, defaultChineseOutput) {
		t.Fatal("chinese_output_enabled was reset by an unrelated settings write")
	}
}
