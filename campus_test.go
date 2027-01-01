package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCampusCallbacks(t *testing.T) {
	for _, tc := range []struct {
		intent, path, record, want string
		public                     bool
	}{
		{"schedule", "/assistant/data/courses", `{"name":"建筑学","dates":["2026-11-24"],"startUnit":1,"endUnit":2}`, "建筑学", false},
		{"scores", "/assistant/data/scores", `{"name":"数学","grade":"优秀","semester":"春","userId":"hidden"}`, "优秀", false},
		{"gpa", "/assistant/data/scores", `{"name":"数学","credit":"2","gpa":"3.25"}`, "3.25", false},
		{"program", "/assistant/data/program", `{"name":"英语","credits":3.5}`, "3.5", false},
		{"classroom", "/assistant/data/rooms/4/2026-11-24/1/2", `{"name":"A201","seats":50}`, "A201", false},
		{"bus", "/bus/NewData/2026-11-24", `{"departureStation":"草堂","arrivalStation":"雁塔","runTime":"15:20"}`, "15:20", true},
		{"campus_map", "/map", `{"name":"图书馆","latitude":34.1,"longitude":108.2}`, "图书馆", true},
	} {
		t.Run(tc.intent, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RequestURI() != tc.path || r.Method != "GET" {
					t.Errorf("unexpected route %s", r.URL.Path)
				}
				auth, service := r.Header.Get("Authorization"), r.Header.Get("X-Assistant-Service")
				if tc.public {
					if auth != "" || service != "" {
						t.Error("public request received credentials")
					}
				} else if auth != "Bearer fixture" || service != "worker" {
					t.Error("missing scoped credentials")
				}
				fmt.Fprintf(w, `{"code":0,"total":1,"data":[%s]}`, tc.record)
			}))
			defer server.Close()
			a := assistant{now: fixedTime, edu: &eduClient{baseURL: server.URL, http: server.Client(), service: "worker", logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
			out := a.dispatch(context.Background(), classification{Intent: tc.intent}, "草堂今天第1-2节", "fixture", "granted", nil)
			if out.Code != "ok" || !strings.Contains(out.Text, tc.want) || strings.Contains(out.Text, "hidden") {
				t.Fatalf("unexpected reply %+v", out)
			}
		})
	}
}

func TestCampusGPA(t *testing.T) {
	rows := gpaRows([]campusRecord{{LessonCode: "a", Gpa: "4", Credit: "3"}, {LessonCode: "b", Gpa: "0", Credit: "1"}, {Gpa: "-", Credit: "5"}})
	if len(rows) != 1 || rows[0].Title != "3.00" {
		t.Fatal(rows)
	}
	if gpaRows([]campusRecord{{Gpa: "NaN", Credit: "1"}}) != nil {
		t.Fatal("invalid GPA")
	}
}

func TestCampusFiltersAndGrantBoundaries(t *testing.T) {
	a := sampleServer().assistant
	for _, intent := range []string{"scores", "gpa", "program", "schedule", "classroom"} {
		for access, want := range map[string]string{"exam_disabled": "academic_disabled", "exam_unavailable": "academic_unavailable", "login_required": "login_required"} {
			got := a.dispatch(context.Background(), classification{Intent: intent}, "草堂今天第1-2节", "sample-session", access, nil)
			if got.Code != want || got.Component != nil {
				t.Errorf("%s/%s: %s", intent, access, got.Code)
			}
		}
	}
	for _, tc := range []struct{ intent, query, message, want string }{
		{"schedule", "", "明天课表", "2026-11-25"},
		{"schedule", "", "2026-11-26 课表", "暂无"},
		{"schedule", "", "2026-02-30 课表", "有效日期"},
		{"campus_map", "图书馆", "位置", "图书馆"},
		{"campus_map", "体育场", "位置", "暂无"},
		{"classroom", "草堂明天第3-4节", "rooms", "2026-11-25 草堂 第3-4节"},
	} {
		got := a.dispatch(context.Background(), classification{Intent: tc.intent, Query: tc.query}, tc.message, "sample-session", "granted", nil)
		if !strings.Contains(got.Text, tc.want) {
			t.Errorf("%s: %s", tc.intent, got.Text)
		}
	}
}

type largeResults struct{ sampleData }

func (largeResults) Read(context.Context, campusRequest, string) ([]campusRecord, error) {
	items := make([]campusRecord, 15)
	for i := range items {
		items[i] = campusRecord{Name: strings.Repeat("&", 250), Grade: strings.Repeat("<", 250), Semester: strings.Repeat(">", 250)}
	}
	return items, nil
}

func TestLargeCampusResultFitsAppStream(t *testing.T) {
	server := sampleServer()
	server.assistant.edu = largeResults{}
	rec := httptest.NewRecorder()
	server.routes().ServeHTTP(rec, newChatRequest(context.Background(), "", "成绩", "", "sample-session"))
	checkEvents(t, rec.Body.String(), "ok", "scores_card")
	if rec.Body.Len() > 65536 || !strings.Contains(rec.Body.String(), "共15条") {
		t.Fatal("missing count or oversized SSE")
	}
}
