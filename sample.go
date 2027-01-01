package main

import (
	"context"
	"strings"
	"time"
)

type sampleData struct {
	now func() time.Time
}

const sampleArticlePath = "联调样例/校园卡"
const sampleArticleSummary = "联调样例。先在测试系统挂失校园卡，再到样例服务窗口办理补卡。"

func (s sampleData) Classify(_ context.Context, message, topic string) (classification, error) {
	switch {
	case strings.Contains(message, "绩点") || strings.Contains(strings.ToLower(message), "gpa"):
		return classification{Intent: "gpa"}, nil
	case strings.Contains(message, "成绩"):
		return classification{Intent: "scores"}, nil
	case strings.Contains(message, "课表") || strings.Contains(message, "课程表") || strings.Contains(message, "有课"):
		return classification{Intent: "schedule"}, nil
	case strings.Contains(message, "培养方案"):
		return classification{Intent: "program"}, nil
	case strings.Contains(message, "空教室"):
		return classification{Intent: "classroom"}, nil
	case strings.Contains(message, "校车"):
		return classification{Intent: "bus"}, nil
	case strings.Contains(message, "地图") || strings.Contains(message, "图书馆"):
		return classification{Intent: "campus_map"}, nil
	case strings.Contains(message, "考试"):
		return classification{Intent: "next_exam"}, nil
	case strings.Contains(message, "校园卡") || strings.Contains(message, "补办") ||
		(topic == "校园卡" && strings.ContainsAny(message, "哪续还再呢")):
		return classification{Intent: "wiki", Query: "校园卡"}, nil
	case strings.Contains(message, "校园") || strings.Contains(message, "办事"):
		return classification{Intent: "wiki", Query: "其他校园办事"}, nil
	default:
		return classification{Intent: "unsupported"}, nil
	}
}

func (s sampleData) Summarize(_ context.Context, _, _ string, docs []article) (wikiAnswer, error) {
	if len(docs) == 1 && docs[0].Path == sampleArticlePath {
		return wikiAnswer{Source: 1, Summary: docs[0].Markdown}, nil
	}
	return wikiAnswer{}, nil
}

func (s sampleData) Exams(_ context.Context, session string) ([]exam, error) {
	now := s.now().In(beijing)
	switch session {
	case "sample-session":
		return []exam{
			{Name: "大学英语（样例）", Time: now.AddDate(0, 0, 3).Format("2006-01-02") + " 14:00-16:00", Location: "教学楼 B202"},
			{Name: "高等数学（样例）", Time: now.AddDate(0, 0, 1).Format("2006-01-02") + " 09:00-11:00", Location: "教学楼 A101"},
		}, nil
	case "sample-empty":
		return []exam{}, nil
	case "sample-error":
		return nil, errUpstream
	default:
		return nil, errLoginRequired
	}
}

func (s sampleData) Search(_ context.Context, query string) ([]string, error) {
	if query == "校园卡" {
		return []string{sampleArticlePath}, nil
	}
	return []string{}, nil
}

func (s sampleData) Article(_ context.Context, path string) (*article, error) {
	if path != sampleArticlePath {
		return nil, nil
	}
	return &article{Path: path, Title: "校园卡挂失与补办（联调样例）", Markdown: sampleArticleSummary}, nil
}

func (s sampleData) Read(ctx context.Context, q campusRequest, grant string) ([]campusRecord, error) {
	if q.intent != "bus" && q.intent != "campus_map" {
		exams, err := s.Exams(ctx, grant)
		if err != nil || len(exams) == 0 {
			return nil, err
		}
	}
	credits := 3.0
	date := s.now().In(beijing)
	switch q.intent {
	case "schedule":
		return []campusRecord{{Name: "高等数学（样例）", Room: "A101", StartUnit: 1, EndUnit: 2, Dates: []string{date.Format(time.DateOnly), date.AddDate(0, 0, 1).Format(time.DateOnly)}}}, nil
	case "scores", "gpa":
		return []campusRecord{{Name: "高等数学（样例）", LessonCode: "M1", Grade: "90", Semester: "样例学期", Gpa: "4.0", Credit: "3"}}, nil
	case "program":
		return []campusRecord{{Name: "高等数学（样例）", Credits: &credits, TermStr: "第一学期"}}, nil
	case "classroom":
		return []campusRecord{{Name: "A101（样例）", BuildingName: "教学楼", Seats: 40}}, nil
	case "bus":
		return []campusRecord{{RunTime: "08:00", DepartureStation: "雁塔（样例）", ArrivalStation: "草堂"}}, nil
	case "campus_map":
		return []campusRecord{{Name: "图书馆（样例）", Campus: "草堂", Latitude: 34.1, Longitude: 108.7}}, nil
	}
	return nil, errUpstream
}
