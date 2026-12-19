package stats

import (
	"strconv"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

const dateLayout = "2006-01-02"

type dateRange struct {
	From  string
	To    string
	Start time.Time
	End   time.Time
}

func parseQuery(project, from, to string, now time.Time) (string, dateRange, error) {
	if project == "" {
		return "", dateRange{}, apperr.New(apperr.InvalidArgument, "parameter project is required")
	}
	if from == "" && to == "" {
		local := now.In(time.Local)
		toDay := civilDate(local.Year(), local.Month(), local.Day())
		return project, makeDateRange(toDay.AddDate(0, 0, -29), toDay), nil
	}
	if from == "" {
		toDay, err := parseLocalDate("to", to)
		if err != nil {
			return "", dateRange{}, err
		}
		return project, makeDateRange(toDay.AddDate(0, 0, -29), toDay), nil
	}
	fromDay, err := parseLocalDate("from", from)
	if err != nil {
		return "", dateRange{}, err
	}
	if to == "" {
		return project, makeDateRange(fromDay, fromDay.AddDate(0, 0, 29)), nil
	}
	toDay, err := parseLocalDate("to", to)
	if err != nil {
		return "", dateRange{}, err
	}
	if fromDay.After(toDay) {
		return "", dateRange{}, apperr.New(apperr.InvalidArgument,
			"parameter from must not be after parameter to: %s > %s", from, to)
	}
	return project, makeDateRange(fromDay, toDay), nil
}

func parseLocalDate(param, raw string) (time.Time, error) {
	if len(raw) == len(dateLayout) && raw[4] == '-' && raw[7] == '-' {
		year, yearOK := parseDateDigits(raw[0:4])
		month, monthOK := parseDateDigits(raw[5:7])
		day, dayOK := parseDateDigits(raw[8:10])
		if yearOK && monthOK && dayOK && month >= 1 && month <= 12 &&
			day >= 1 && day <= daysInMonth(year, time.Month(month)) {
			return civilDate(year, time.Month(month), day), nil
		}
	}
	return time.Time{}, apperr.New(apperr.InvalidArgument,
		"parameter %s must be a date in YYYY-MM-DD format: %q", param, raw)
}

func parseDateDigits(text string) (int, bool) {
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	value, err := strconv.Atoi(text)
	if err != nil {
		return 0, false
	}
	return value, true
}

func daysInMonth(year int, month time.Month) int {
	switch month {
	case time.April, time.June, time.September, time.November:
		return 30
	case time.February:
		if isLeapYear(year) {
			return 29
		}
		return 28
	default:
		return 31
	}
}

func isLeapYear(year int) bool {
	return year%4 == 0 && (year%100 != 0 || year%400 == 0)
}

func civilDate(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func makeDateRange(fromDay, toDay time.Time) dateRange {
	nextDay := toDay.AddDate(0, 0, 1)
	return dateRange{
		From:  fromDay.Format(dateLayout),
		To:    toDay.Format(dateLayout),
		Start: localDayStart(fromDay),
		End:   localDayStart(nextDay),
	}
}

func localDayStart(day time.Time) time.Time {
	year, month, date := day.Date()
	return localDateStart(year, month, date, time.Local)
}

func localDateStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	naive := time.Date(year, month, day, 0, 0, 0, 0, loc)
	order := localDateOrder(naive, loc, year, month, day)
	if order == 0 {
		return naive
	}
	if order > 0 {
		return naive
	}
	lo := naive
	hi := naive.Add(24 * time.Hour)
	for i := 0; i < 2 && localDateOrder(hi, loc, year, month, day) < 0; i++ {
		hi = hi.Add(24 * time.Hour)
	}
	if localDateOrder(hi, loc, year, month, day) < 0 {
		return hi
	}
	for hi.Sub(lo) > time.Nanosecond {
		mid := lo.Add(hi.Sub(lo) / 2)
		if localDateOrder(mid, loc, year, month, day) < 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

func localDateOrder(at time.Time, loc *time.Location, year int, month time.Month, day int) int {
	gotYear, gotMonth, gotDay := at.In(loc).Date()
	switch {
	case gotYear != year:
		if gotYear < year {
			return -1
		}
		return 1
	case gotMonth != month:
		if gotMonth < month {
			return -1
		}
		return 1
	case gotDay != day:
		if gotDay < day {
			return -1
		}
		return 1
	default:
		return 0
	}
}
