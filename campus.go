package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type campusRequest struct {
	intent, date, query, campus string
	campusID, first, last       int
}

// Only fields used in a card are decoded. No raw response goes to the model.
type campusRecord struct {
	Name, Room, Semester, Grade, Gpa, Credit, LessonCode string
	IsMinor                                              bool
	Dates                                                []string
	StartUnit, EndUnit                                   int
	Credits                                              *float64
	TermStr, CourseTypeName, BuildingName                string
	Seats                                                int
	DepartureStation, ArrivalStation, RunTime            string
	Campus, Address, Category                            string
	Latitude, Longitude                                  float64
}

type campusRow struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
}
type campusData struct {
	Heading string      `json:"heading"`
	Rows    []campusRow `json:"rows"`
}

func (e *eduClient) Read(ctx context.Context, q campusRequest, grant string) (items []campusRecord, err error) {
	var path string
	switch q.intent {
	case "schedule":
		path = "/assistant/data/courses"
	case "scores", "gpa":
		path = "/assistant/data/scores"
	case "program":
		path = "/assistant/data/program"
	case "classroom":
		path = fmt.Sprintf("/assistant/data/rooms/%d/%s/%d/%d", q.campusID, q.date, q.first, q.last)
	case "bus":
		path = "/bus/NewData/" + q.date
	case "campus_map":
		path = "/map"
	default:
		return nil, errUpstream
	}
	start := time.Now()
	defer func() { logTool(e.logger, q.intent, start, err) }()
	var status int
	return eduList[campusRecord](ctx, e, path, grant, &status)
}

var periods = regexp.MustCompile(`第?([0-9]{1,2})(?:\s*[-~～到至、]\s*第?([0-9]{1,2}))?\s*节`)
var explicitDate = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}`)

func campusUnavailable() reply {
	return reply{Code: "academic_unavailable", Text: "暂时无法读取数据，请稍后重试。"}
}

func (a *assistant) campus(ctx context.Context, intent, message, query, grant string, secrets []string) reply {
	q := campusRequest{intent: intent, query: query}
	if intent == "schedule" || intent == "bus" || intent == "classroom" {
		now := a.now().In(beijing)
		switch {
		case explicitDate.MatchString(message):
			q.date = explicitDate.FindString(message)
			if _, err := time.Parse(time.DateOnly, q.date); err != nil {
				return reply{Code: "invalid_date", Text: "请提供有效日期。"}
			}
		case strings.Contains(message, "后天"):
			q.date = now.AddDate(0, 0, 2).Format(time.DateOnly)
		case strings.Contains(message, "明天") || strings.Contains(message, "明日") || strings.Contains(message, "明早") || strings.Contains(message, "明晚"):
			q.date = now.AddDate(0, 0, 1).Format(time.DateOnly)
		case intent != "schedule" || strings.Contains(message, "今"):
			q.date = now.Format(time.DateOnly)
		}
	}
	if intent == "classroom" {
		for i, c := range []string{"雁塔", "东校区", "草堂"} {
			if strings.Contains(message, c) {
				q.campus = c
				q.campusID = i + 2
				break
			}
		}
		if m := periods.FindStringSubmatch(message); m != nil {
			q.first, _ = strconv.Atoi(m[1])
			q.last = q.first
			if m[2] != "" {
				q.last, _ = strconv.Atoi(m[2])
			}
		}
		if q.campusID == 0 || q.first < 1 || q.last < q.first || q.last > 16 {
			return reply{Code: "clarify", Text: "请在问题中写明校区和节次，例如“草堂今天第1-2节有哪些空教室？”"}
		}
	}
	items, err := a.edu.Read(ctx, q, grant)
	if errors.Is(err, errLoginRequired) {
		return reply{Code: "login_required", Text: "请重新登录教务后查询。"}
	}
	if err != nil {
		return campusUnavailable()
	}
	heading, rows := q.rows(items)
	if heading == "" {
		return campusUnavailable()
	}
	if len(rows) == 0 {
		return reply{Code: "no_results", Text: heading + "暂无符合条件的数据。"}
	}
	// Both fallback text and component share the App's 64 KiB SSE budget.
	total := len(rows)
	rows = rows[:min(10, total)]
	for len(rows) > 1 {
		encoded, _ := json.Marshal(rows)
		if len(encoded) <= 30000 {
			break
		}
		rows = rows[:len(rows)-1]
	}
	if total > len(rows) {
		heading += fmt.Sprintf(" · 共%d条，显示前%d条", total, len(rows))
	}
	var text strings.Builder
	text.WriteString(heading)
	for _, r := range rows {
		if !validText(r.Title, 256) || !validText(r.Detail, 512) || containsSecret(r.Title+r.Detail, secrets) {
			return campusUnavailable()
		}
		fmt.Fprintf(&text, "\n%s · %s", r.Title, r.Detail)
	}
	return reply{Code: "ok", Text: text.String(), Component: &component{Version: 1, Type: intent + "_card", Data: campusData{heading, rows}}}
}

func (q campusRequest) rows(items []campusRecord) (string, []campusRow) {
	var rows []campusRow
	switch q.intent {
	case "schedule":
		for _, x := range items {
			if x.StartUnit < 1 || x.EndUnit < x.StartUnit || len(x.Dates) == 0 {
				return "", nil
			}
			for _, d := range x.Dates {
				if _, err := time.Parse(time.DateOnly, d); err != nil || d == "0001-01-01" {
					return "", nil
				}
				if q.date == "" || q.date == d {
					rows = append(rows, campusRow{x.Name, fmt.Sprintf("%s 第%02d-%02d节 %s", d, x.StartUnit, x.EndUnit, x.Room)})
				}
			}
		}
		slices.SortStableFunc(rows, func(a, b campusRow) int { return strings.Compare(a.Detail, b.Detail) })
		if q.date != "" {
			return q.date + " 课程表", rows
		}
		return "本学期课程表", rows
	case "scores":
		for _, x := range items {
			if !validText(x.Grade, 256) {
				return "", nil
			}
			rows = append(rows, campusRow{x.Name, strings.TrimSpace(x.Semester + " · " + x.Grade)})
		}
		return "各学期成绩", rows
	case "gpa":
		return "累计绩点（按光序学分加权估算）", gpaRows(items)
	case "program":
		for _, x := range items {
			if x.Credits == nil || *x.Credits < 0 {
				return "", nil
			}
			rows = append(rows, campusRow{x.Name, fmt.Sprintf("%g 学分 %s %s", *x.Credits, x.CourseTypeName, x.TermStr)})
		}
		return "培养方案", rows
	case "classroom":
		for _, x := range items {
			rows = append(rows, campusRow{x.Name, fmt.Sprintf("%s %d 座", x.BuildingName, x.Seats)})
		}
		return fmt.Sprintf("%s %s 第%d-%d节空教室", q.date, q.campus, q.first, q.last), rows
	case "bus":
		for _, x := range items {
			if x.DepartureStation == "" || x.ArrivalStation == "" {
				return "", nil
			}
			rows = append(rows, campusRow{x.RunTime, x.DepartureStation + " → " + x.ArrivalStation})
		}
		slices.SortStableFunc(rows, func(a, b campusRow) int { return strings.Compare(a.Title, b.Title) })
		return q.date + " 校车", rows
	case "campus_map":
		for _, x := range items {
			if !strings.Contains(x.Name+x.Category+x.Campus+x.Address, q.query) {
				continue
			}
			if x.Latitude <= 0 || x.Latitude > 90 || x.Longitude <= 0 || x.Longitude > 180 {
				return "", nil
			}
			rows = append(rows, campusRow{x.Name, strings.TrimSpace(fmt.Sprintf("%s %s %s (%.6f, %.6f)", x.Campus, x.Category, x.Address, x.Latitude, x.Longitude))})
		}
		return "校园地图", rows
	}
	return "", nil
}

// Match ScoreList._calculateGpaFromCourses: highest per code plus non-minor records.
func gpaRows(items []campusRecord) []campusRow {
	best := map[string]int{}
	for i, x := range items {
		if x.LessonCode == "" {
			continue
		}
		prev, ok := best[x.LessonCode]
		if !ok {
			best[x.LessonCode] = i
			continue
		}
		g, err := strconv.ParseFloat(x.Gpa, 64)
		old, e := strconv.ParseFloat(items[prev].Gpa, 64)
		if err == nil && e == nil && g > old {
			best[x.LessonCode] = i
		}
	}
	var total, weighted float64
	for i, x := range items {
		g, e := strconv.ParseFloat(x.Gpa, 64)
		c, err := strconv.ParseFloat(x.Credit, 64)
		if e != nil || err != nil || c <= 0 || g < 0 || math.IsNaN(c+g) || math.IsInf(c+g, 0) {
			continue
		}
		n := 0
		if !x.IsMinor {
			n++
		}
		if x.LessonCode != "" && best[x.LessonCode] == i {
			n++
		}
		total += float64(n) * c
		weighted += float64(n) * c * g
	}
	if total == 0 || math.IsInf(weighted+total, 0) {
		return nil
	}
	return []campusRow{{fmt.Sprintf("%.2f", weighted/total), "GPA"}}
}
