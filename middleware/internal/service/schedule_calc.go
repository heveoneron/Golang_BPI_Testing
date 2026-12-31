package service

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/repository"
)

const (
	ScheduleTypeInterval = "INTERVAL"
	ScheduleTypeDaily    = "DAILY"
	ScheduleTypeWeekly   = "WEEKLY"
	ScheduleTypeMonthly  = "MONTHLY"
	ScheduleTypeCron     = "CRON"

	UnitSeconds = "SECONDS"
	UnitMinutes = "MINUTES"
	UnitHours   = "HOURS"
	UnitDays    = "DAYS"
	UnitWeeks   = "WEEKS"
	UnitMonths  = "MONTHS"
)

// NormalizeAndValidateSchedule memvalidasi dan menormalkan konfigurasi jadwal dinamis sebuah modul.
func NormalizeAndValidateSchedule(in repository.ModuleSchedule) (repository.ModuleSchedule, []string) {
	out := in
	var errs []string

	out.ScheduleType = strings.ToUpper(strings.TrimSpace(out.ScheduleType))
	if out.ScheduleType == "" {
		out.ScheduleType = ScheduleTypeInterval
	}

	out.IntervalUnit = strings.ToUpper(strings.TrimSpace(out.IntervalUnit))
	if out.IntervalUnit == "" {
		out.IntervalUnit = UnitMinutes
	}

	switch out.ScheduleType {
	case ScheduleTypeInterval:
		val := out.IntervalValue
		if val <= 0 {
			val = out.IntervalMinutes
		}
		out.IntervalValue = val

		maxVal, unitErr := maxIntervalForUnit(out.IntervalUnit)
		if unitErr != "" {
			errs = append(errs, unitErr)
		} else if val < 1 || val > maxVal {
			if out.IntervalUnit == UnitMinutes && in.ScheduleType == "" {
				errs = append(errs, fmt.Sprintf("interval must be 1–%d minutes", maxVal))
			} else {
				errs = append(errs, fmt.Sprintf("interval must be 1–%d %s", maxVal, strings.ToLower(out.IntervalUnit)))
			}
		}
		out.RunTime = normalizeTimeOrDefault(out.RunTime, "00:00:00")
		out.WeeklyDays = ""
		out.MonthlyDays = ""
		out.CronExpr = ""
		out.IntervalMinutes = intervalToLegacyMinutes(val, out.IntervalUnit)

	case ScheduleTypeDaily:
		normTime, _, _, _, ok := parseRunTime(out.RunTime)
		if !ok {
			errs = append(errs, "daily run time must be HH:MM or HH:MM:SS (00:00:00–23:59:59)")
		} else {
			out.RunTime = normTime
		}
		out.IntervalValue = 1
		out.IntervalUnit = UnitDays
		out.WeeklyDays = ""
		out.MonthlyDays = ""
		out.CronExpr = ""
		out.IntervalMinutes = 1440

	case ScheduleTypeWeekly:
		normTime, _, _, _, ok := parseRunTime(out.RunTime)
		if !ok {
			errs = append(errs, "weekly run time must be HH:MM or HH:MM:SS")
		} else {
			out.RunTime = normTime
		}
		days, normDays, dayErr := parseWeeklyDays(out.WeeklyDays)
		if dayErr != "" || len(days) == 0 {
			if dayErr == "" {
				dayErr = "select at least one day of the week"
			}
			errs = append(errs, dayErr)
		} else {
			out.WeeklyDays = normDays
		}
		out.IntervalValue = 1
		out.IntervalUnit = UnitWeeks
		out.MonthlyDays = ""
		out.CronExpr = ""
		out.IntervalMinutes = 10080

	case ScheduleTypeMonthly:
		normTime, _, _, _, ok := parseRunTime(out.RunTime)
		if !ok {
			errs = append(errs, "monthly run time must be HH:MM or HH:MM:SS")
		} else {
			out.RunTime = normTime
		}
		nums, hasLast, normMonthly, mErr := parseMonthlyDays(out.MonthlyDays)
		if mErr != "" || (len(nums) == 0 && !hasLast) {
			if mErr == "" {
				mErr = "select at least one day of the month (1–31 or L)"
			}
			errs = append(errs, mErr)
		} else {
			out.MonthlyDays = normMonthly
		}
		out.IntervalValue = 1
		out.IntervalUnit = UnitMonths
		out.WeeklyDays = ""
		out.CronExpr = ""
		out.IntervalMinutes = 10080

	case ScheduleTypeCron:
		expr := strings.Join(strings.Fields(out.CronExpr), " ")
		spec, cErr := parseCronExpr(expr)
		if cErr != nil {
			errs = append(errs, cErr.Error())
		} else if next := spec.nextAfter(time.Now()); next == nil {
			errs = append(errs, "cron expression never matches a valid calendar date")
		}
		out.CronExpr = expr
		out.IntervalValue = 1
		out.IntervalUnit = UnitMinutes
		out.RunTime = "00:00:00"
		out.WeeklyDays = ""
		out.MonthlyDays = ""
		out.IntervalMinutes = 1

	default:
		errs = append(errs, "schedule_type must be INTERVAL, DAILY, WEEKLY, MONTHLY or CRON")
	}

	return out, errs
}

func maxIntervalForUnit(unit string) (int, string) {
	switch unit {
	case UnitSeconds:
		return 86400, ""
	case UnitMinutes:
		return 43200, ""
	case UnitHours:
		return 720, ""
	case UnitDays:
		return 365, ""
	case UnitWeeks:
		return 52, ""
	case UnitMonths:
		return 12, ""
	default:
		return 0, "interval_unit must be SECONDS, MINUTES, HOURS, DAYS, WEEKS or MONTHS"
	}
}

func intervalToLegacyMinutes(val int, unit string) int {
	if val < 1 {
		return 1
	}
	var mins int
	switch unit {
	case UnitSeconds:
		mins = (val + 59) / 60
	case UnitMinutes:
		mins = val
	case UnitHours:
		mins = val * 60
	case UnitDays:
		mins = val * 1440
	case UnitWeeks:
		mins = val * 10080
	case UnitMonths:
		mins = val * 10080
	default:
		mins = val
	}
	if mins < 1 {
		return 1
	}
	if mins > 10080 {
		return 10080
	}
	return mins
}

func normalizeTimeOrDefault(raw, def string) string {
	norm, _, _, _, ok := parseRunTime(raw)
	if !ok {
		return def
	}
	return norm
}

func parseRunTime(raw string) (norm string, hour, min, sec int, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, 0, 0, false
	}
	parts := strings.Split(s, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return "", 0, 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	secVal := 0
	var err3 error
	if len(parts) == 3 {
		secVal, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil {
		return "", 0, 0, 0, false
	}
	if h < 0 || h > 23 || m < 0 || m > 59 || secVal < 0 || secVal > 59 {
		return "", 0, 0, 0, false
	}
	return fmt.Sprintf("%02d:%02d:%02d", h, m, secVal), h, m, secVal, true
}

func parseWeeklyDays(raw string) ([]time.Weekday, string, string) {
	nameMap := map[string]time.Weekday{
		"0": time.Sunday, "7": time.Sunday, "SUN": time.Sunday, "SUNDAY": time.Sunday, "MIN": time.Sunday, "MINGGU": time.Sunday,
		"1": time.Monday, "MON": time.Monday, "MONDAY": time.Monday, "SEN": time.Monday, "SENIN": time.Monday,
		"2": time.Tuesday, "TUE": time.Tuesday, "TUESDAY": time.Tuesday, "SEL": time.Tuesday, "SELASA": time.Tuesday,
		"3": time.Wednesday, "WED": time.Wednesday, "WEDNESDAY": time.Wednesday, "RAB": time.Wednesday, "RABU": time.Wednesday,
		"4": time.Thursday, "THU": time.Thursday, "THURSDAY": time.Thursday, "KAM": time.Thursday, "KAMIS": time.Thursday,
		"5": time.Friday, "FRI": time.Friday, "FRIDAY": time.Friday, "JUM": time.Friday, "JUMAT": time.Friday,
		"6": time.Saturday, "SAT": time.Saturday, "SATURDAY": time.Saturday, "SAB": time.Saturday, "SABTU": time.Saturday,
	}
	seen := map[time.Weekday]bool{}
	for _, tok := range strings.Split(raw, ",") {
		k := strings.ToUpper(strings.TrimSpace(tok))
		if k == "" {
			continue
		}
		wd, ok := nameMap[k]
		if !ok {
			return nil, "", fmt.Sprintf("invalid weekday %q (use 0–6 or Mon–Sun)", tok)
		}
		seen[wd] = true
	}
	if len(seen) == 0 {
		return nil, "", "select at least one day of the week"
	}
	var out []time.Weekday
	var labels []string
	// Urutkan Mon(1)..Sat(6), Sun(0) atau numerik 0..6: konsisten pakai numerik 0..6 untuk backend
	for d := time.Sunday; d <= time.Saturday; d++ {
		if seen[d] {
			out = append(out, d)
			labels = append(labels, strconv.Itoa(int(d)))
		}
	}
	return out, strings.Join(labels, ","), ""
}

func parseMonthlyDays(raw string) ([]int, bool, string, string) {
	seen := map[int]bool{}
	hasLast := false
	for _, tok := range strings.Split(raw, ",") {
		k := strings.ToUpper(strings.TrimSpace(tok))
		if k == "" {
			continue
		}
		if k == "L" || k == "LAST" {
			hasLast = true
			continue
		}
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 || n > 31 {
			return nil, false, "", fmt.Sprintf("invalid month day %q (use 1–31 or L)", tok)
		}
		seen[n] = true
	}
	if len(seen) == 0 && !hasLast {
		return nil, false, "", "select at least one date of the month (1–31 or L)"
	}
	var nums []int
	for d := range seen {
		nums = append(nums, d)
	}
	sort.Ints(nums)
	parts := make([]string, 0, len(nums)+1)
	for _, d := range nums {
		parts = append(parts, strconv.Itoa(d))
	}
	if hasLast {
		parts = append(parts, "L")
	}
	return nums, hasLast, strings.Join(parts, ","), ""
}

// ComputeNextRun menghitung waktu eksekusi berikutnya untuk modul AUTO dengan presisi hingga 1 detik.
func ComputeNextRun(m repository.ModuleSchedule, started, now time.Time) *time.Time {
	if m.Mode != ModeAuto {
		return nil
	}
	loc := now.Location()
	if loc == nil {
		loc = time.Local
	}
	base := started.In(loc)
	if m.LastRunAt != nil && m.LastRunAt.In(loc).After(base) {
		base = m.LastRunAt.In(loc)
	}
	if !m.UpdatedAt.IsZero() && m.UpdatedAt.In(loc).After(base) {
		base = m.UpdatedAt.In(loc)
	}

	schedType := strings.ToUpper(strings.TrimSpace(m.ScheduleType))
	if schedType == "" {
		schedType = ScheduleTypeInterval
	}

	switch schedType {
	case ScheduleTypeInterval:
		val := m.IntervalValue
		if val <= 0 {
			val = m.IntervalMinutes
		}
		if val <= 0 {
			val = 1
		}
		unit := strings.ToUpper(strings.TrimSpace(m.IntervalUnit))
		if unit == "" {
			unit = UnitMinutes
		}
		var next time.Time
		switch unit {
		case UnitSeconds:
			next = base.Add(time.Duration(val) * time.Second)
		case UnitMinutes:
			next = base.Add(time.Duration(val) * time.Minute)
		case UnitHours:
			next = base.Add(time.Duration(val) * time.Hour)
		case UnitDays:
			next = base.AddDate(0, 0, val)
		case UnitWeeks:
			next = base.AddDate(0, 0, val*7)
		case UnitMonths:
			next = addMonthsClamped(base, val)
		default:
			next = base.Add(time.Duration(val) * time.Minute)
		}
		return &next

	case ScheduleTypeDaily:
		_, hh, mm, ss, ok := parseRunTime(m.RunTime)
		if !ok {
			return nil
		}
		cand := time.Date(base.Year(), base.Month(), base.Day(), hh, mm, ss, 0, loc)
		if !cand.After(base) {
			cand = cand.AddDate(0, 0, 1)
		}
		return &cand

	case ScheduleTypeWeekly:
		_, hh, mm, ss, ok := parseRunTime(m.RunTime)
		if !ok {
			return nil
		}
		days, _, errMsg := parseWeeklyDays(m.WeeklyDays)
		if errMsg != "" || len(days) == 0 {
			return nil
		}
		allowed := map[time.Weekday]bool{}
		for _, d := range days {
			allowed[d] = true
		}
		for offset := 0; offset <= 7; offset++ {
			dayDate := base.AddDate(0, 0, offset)
			if !allowed[dayDate.Weekday()] {
				continue
			}
			cand := time.Date(dayDate.Year(), dayDate.Month(), dayDate.Day(), hh, mm, ss, 0, loc)
			if cand.After(base) {
				return &cand
			}
		}
		return nil

	case ScheduleTypeMonthly:
		_, hh, mm, ss, ok := parseRunTime(m.RunTime)
		if !ok {
			return nil
		}
		nums, hasLast, _, errMsg := parseMonthlyDays(m.MonthlyDays)
		if errMsg != "" || (len(nums) == 0 && !hasLast) {
			return nil
		}
		allowed := map[int]bool{}
		for _, n := range nums {
			allowed[n] = true
		}
		y, mo := base.Year(), base.Month()
		for i := 0; i < 48; i++ {
			firstOfMonth := time.Date(y, mo, 1, 0, 0, 0, 0, loc)
			lastDay := daysInMonth(firstOfMonth.Year(), firstOfMonth.Month(), loc)
			for day := 1; day <= lastDay; day++ {
				if allowed[day] || (hasLast && day == lastDay) {
					cand := time.Date(firstOfMonth.Year(), firstOfMonth.Month(), day, hh, mm, ss, 0, loc)
					if cand.After(base) {
						return &cand
					}
				}
			}
			mo++
			if mo > 12 {
				mo = 1
				y++
			}
		}
		return nil

	case ScheduleTypeCron:
		spec, err := parseCronExpr(m.CronExpr)
		if err != nil {
			return nil
		}
		return spec.nextAfter(base)

	default:
		next := base.Add(time.Duration(maxInt(m.IntervalMinutes, 1)) * time.Minute)
		return &next
	}
}

func addMonthsClamped(t time.Time, months int) time.Time {
	targetMonth := int(t.Month()) - 1 + months
	targetYear := t.Year() + targetMonth/12
	targetMonth = targetMonth%12 + 1
	maxDay := daysInMonth(targetYear, time.Month(targetMonth), t.Location())
	day := t.Day()
	if day > maxDay {
		day = maxDay
	}
	return time.Date(targetYear, time.Month(targetMonth), day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

func daysInMonth(year int, month time.Month, loc *time.Location) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// --------------------- Standard 5-field & 6-field Cron Parser ---------------------

type cronSpec struct {
	sec, min, hour, dom, mon, dow [64]bool
	domWild, dowWild              bool
}

var monthAliases = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dowAliases = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6,
}

func parseCronExpr(expr string) (cronSpec, error) {
	var spec cronSpec
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 && len(fields) != 6 {
		return spec, fmt.Errorf("cron expression must have 5 fields (min hr dom mon dow) or 6 fields (sec min hr dom mon dow)")
	}
	idx := 0
	if len(fields) == 6 {
		if err := parseCronField(fields[idx], 0, 59, nil, &spec.sec); err != nil {
			return spec, fmt.Errorf("cron seconds: %w", err)
		}
		idx++
	} else {
		spec.sec[0] = true
	}

	if err := parseCronField(fields[idx], 0, 59, nil, &spec.min); err != nil {
		return spec, fmt.Errorf("cron minute: %w", err)
	}
	if err := parseCronField(fields[idx+1], 0, 23, nil, &spec.hour); err != nil {
		return spec, fmt.Errorf("cron hour: %w", err)
	}
	spec.domWild = fields[idx+2] == "*"
	if err := parseCronField(fields[idx+2], 1, 31, nil, &spec.dom); err != nil {
		return spec, fmt.Errorf("cron day-of-month: %w", err)
	}
	if err := parseCronField(fields[idx+3], 1, 12, monthAliases, &spec.mon); err != nil {
		return spec, fmt.Errorf("cron month: %w", err)
	}
	spec.dowWild = fields[idx+4] == "*"
	if err := parseCronField(fields[idx+4], 0, 7, dowAliases, &spec.dow); err != nil {
		return spec, fmt.Errorf("cron day-of-week: %w", err)
	}
	if spec.dow[7] {
		spec.dow[0] = true
		spec.dow[7] = false
	}
	return spec, nil
}

func parseCronField(field string, minVal, maxVal int, aliases map[string]int, bits *[64]bool) error {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("empty token in %q", field)
		}
		step := 1
		rangePart := part
		if slash := strings.IndexByte(part, '/'); slash >= 0 {
			rangePart = part[:slash]
			stepStr := part[slash+1:]
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid step %q", part)
			}
			step = n
		}
		var start, end int
		if rangePart == "*" {
			start, end = minVal, maxVal
		} else if dash := strings.IndexByte(rangePart, '-'); dash >= 0 {
			a, err1 := parseCronAtom(rangePart[:dash], aliases)
			b, err2 := parseCronAtom(rangePart[dash+1:], aliases)
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return fmt.Errorf("invalid range %q (%d–%d)", part, minVal, maxVal)
			}
			start, end = a, b
		} else {
			a, err := parseCronAtom(rangePart, aliases)
			if err != nil || a < minVal || a > maxVal {
				return fmt.Errorf("value %q out of range (%d–%d)", part, minVal, maxVal)
			}
			start = a
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = a
			}
		}
		for v := start; v <= end; v += step {
			bits[v] = true
		}
	}
	return nil
}

func parseCronAtom(raw string, aliases map[string]int) (int, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if aliases != nil {
		if v, ok := aliases[s]; ok {
			return v, nil
		}
	}
	return strconv.Atoi(s)
}

func (s cronSpec) matchesDay(t time.Time) bool {
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
	if s.domWild && s.dowWild {
		return true
	}
	if s.domWild {
		return dowMatch
	}
	if s.dowWild {
		return domMatch
	}
	// Standard POSIX cron: if both DOM and DOW are restricted, either matches (OR)
	return domMatch || dowMatch
}

func (s cronSpec) nextAfter(after time.Time) *time.Time {
	loc := after.Location()
	if loc == nil {
		loc = time.Local
	}
	t := after.In(loc).Truncate(time.Second).Add(time.Second)
	limit := t.AddDate(4, 0, 0)

	for t.Before(limit) {
		if !s.mon[int(t.Month())] {
			t = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, 1, 0)
			continue
		}
		if !s.matchesDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
			continue
		}
		if !s.hour[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc).Add(time.Hour)
			continue
		}
		if !s.min[t.Minute()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc).Add(time.Minute)
			continue
		}
		if !s.sec[t.Second()] {
			t = t.Add(time.Second)
			continue
		}
		return &t
	}
	return nil
}
