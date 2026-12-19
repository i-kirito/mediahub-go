package notify

import (
	"context"
	"fmt"
	"testing"
)

func TestGapAutofillLibraryEventAndWeCom(t *testing.T) {
	wecom := &fakeWeCom{}
	disabled := false
	s := NewEngine(Config{EnableLibraryNotify: &disabled}, Dependencies{WeCom: wecom})
	var got []string
	s.AttachGapEpisodeAdded(func(_ context.Context, series string, season, episode int) error {
		got = append(got, fmt.Sprintf("%s:%d:%d", series, season, episode))
		return nil
	})
	for _, json := range []string{
		`{"Event":"library.new","Item":{"Type":"Episode","SeriesId":"series","ParentIndexNumber":1,"IndexNumber":5}}`,
		`{"Event":"item.added","Item":{"Type":"Episode","SeriesId":"series","ParentIndexNumber":0,"IndexNumber":6}}`,
		`{"Event":"item.added","Item":{"Type":"Episode","SeriesId":"series","IndexNumber":8}}`,
	} {
		event, err := ParseWebhookPayload([]byte(json))
		if err != nil {
			t.Fatal(err)
		}
		s.HandleEvent(context.Background(), event)
	}
	if fmt.Sprint(got) != "[series:1:5 series:0:6]" {
		t.Fatal(got)
	}
	if err := s.SendGapAutoFillSummary(context.Background(), "缺集巡检：完成 1 次转存"); err != nil {
		t.Fatal(err)
	}
	dryClient := &fakeWeCom{}
	dry := NewEngine(Config{DryRun: true}, Dependencies{WeCom: dryClient})
	if err := dry.SendGapAutoFillSummary(context.Background(), "预演"); err != nil {
		t.Fatal(err)
	}
	if wecom.count() != 1 || dryClient.count() != 0 {
		t.Fatal("unexpected WeCom sends")
	}
}
