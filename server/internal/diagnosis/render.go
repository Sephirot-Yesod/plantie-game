package diagnosis

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
)

// Reader is who a report is rendered for.
type Reader struct {
	Locale          string
	TemperatureUnit string // "celsius" or "fahrenheit"
	IsVIP           bool
}

// Temperature formats a temperature given in °C in the reader's unit, e.g. "24°C" / "75°F".
func Temperature(celsius float64, unit string) string {
	if unit == "fahrenheit" {
		return fmt.Sprintf("%.0f°F", math.Round(celsius*9/5+32))
	}
	return fmt.Sprintf("%.0f°C", math.Round(celsius))
}

// TemperatureDelta formats a temperature difference given in °C, e.g. "1.5°C" / "2.7°F".
func TemperatureDelta(celsius float64, unit string) string {
	symbol := "°C"
	if unit == "fahrenheit" {
		celsius, symbol = celsius*9/5, "°F"
	}
	return trimZero(fmt.Sprintf("%.1f", celsius)) + symbol
}

func trimZero(s string) string { return strings.TrimSuffix(s, ".0") }

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// text renders one message for a reader. Parameter names carry their unit (see Msg).
func (s *Service) text(m Msg, r Reader) string {
	params := make(map[string]any, len(m.Params))
	for name, value := range m.Params {
		n, isNumber := number(value)
		switch {
		case isNumber && strings.HasSuffix(name, "_dc"):
			params[name] = TemperatureDelta(n, r.TemperatureUnit)
		case isNumber && strings.HasSuffix(name, "_c"):
			params[name] = Temperature(n, r.TemperatureUnit)
		case name == "species":
			params[name] = s.Plants.SpeciesName(r.Locale, fmt.Sprint(value))
		default:
			params[name] = value
		}
	}
	return s.Catalog.Text(r.Locale, m.Key, params)
}

func decodeReport(d db.Diagnosis) (Report, error) {
	var rep Report
	err := json.Unmarshal(d.Report, &rep)
	return rep, err
}

// Summary renders the list form of a report.
func (s *Service) Summary(d db.Diagnosis, r Reader) apigen.DiagnosisSummary {
	return apigen.DiagnosisSummary{
		Id:          d.ID,
		PlantId:     d.PlantID,
		PlantName:   d.PlantName,
		CreatedAt:   d.CreatedAt,
		Score:       int32(d.Score),
		Verdict:     d.Verdict,
		VerdictText: s.Catalog.Text(r.Locale, "srv.dx.verdict."+d.Verdict, nil),
		Summary:     s.Catalog.Text(r.Locale, "srv.dx.summary."+d.Verdict, map[string]any{"plant": d.PlantName}),
	}
}

// Render turns a stored report into its wire form for one reader.
func (s *Service) Render(d db.Diagnosis, r Reader) (apigen.Diagnosis, error) {
	rep, err := decodeReport(d)
	if err != nil {
		return apigen.Diagnosis{}, fmt.Errorf("stored report %s is unreadable: %w", d.ID, err)
	}
	summary := s.Summary(d, r)
	out := apigen.Diagnosis{
		Id:          d.ID,
		PlantId:     d.PlantID,
		PlantName:   d.PlantName,
		SpeciesKey:  d.SpeciesKey,
		SpeciesName: s.Plants.SpeciesName(r.Locale, d.SpeciesKey),
		CreatedAt:   d.CreatedAt,
		Score:       int32(d.Score),
		Verdict:     d.Verdict,
		VerdictText: summary.VerdictText,
		Summary:     summary.Summary,
		Confidence:  rep.Confidence,
		Dimensions:  make([]apigen.DiagnosisDimension, 0, len(rep.Dimensions)),
		Tips:        make([]string, 0, len(rep.Tips)),
		CarePlan:    make([]apigen.CarePlanDay, 0, len(rep.Plan)),
		Expert:      apigen.ExpertDiagnosis{Locked: !r.IsVIP, Sections: []apigen.ExpertSection{}},
		Charged:     d.Charged,
	}
	if rep.Confidence == ConfidenceLow {
		note := s.Catalog.Text(r.Locale, "srv.dx.confidence.low", map[string]any{"samples": rep.Samples})
		out.ConfidenceNote = &note
	}

	for _, dim := range rep.Dimensions {
		item := apigen.DiagnosisDimension{
			Key:    dim.Key,
			Name:   s.Catalog.Text(r.Locale, "srv.metric."+dim.Key+".name", nil),
			Status: dim.Status,
			Text:   s.text(dim.Message, r),
			Value:  dim.Value,
		}
		switch dim.Status {
		case StatusNotMeasured:
			item.StatusText = s.Catalog.Text(r.Locale, "srv.metric.not_measured", nil)
		case StatusNoData:
			item.StatusText = s.Catalog.Text(r.Locale, "srv.metric.no_data", nil)
		default:
			item.StatusText = s.Catalog.Text(r.Locale, "srv.metric."+dim.Key+"."+dim.Status, nil)
		}
		if dim.Score != nil {
			score := int32(*dim.Score)
			item.Score = &score
		}
		if dim.Value != nil {
			unit := "percent"
			if dim.Key == assess.Temperature {
				unit = "celsius"
			}
			item.Unit = &unit
		}
		out.Dimensions = append(out.Dimensions, item)
	}

	for _, tip := range rep.Tips {
		out.Tips = append(out.Tips, s.text(tip, r))
	}

	first, err := time.Parse("2006-01-02", rep.FirstDay)
	if err != nil {
		first = d.CreatedAt
	}
	for _, day := range rep.Plan {
		tasks := make([]string, 0, len(day.Tasks))
		for _, task := range day.Tasks {
			tasks = append(tasks, s.text(task, r))
		}
		if len(tasks) == 0 {
			tasks = append(tasks, s.Catalog.Text(r.Locale, "srv.dx.plan.rest", nil))
		}
		out.CarePlan = append(out.CarePlan, apigen.CarePlanDay{
			Day:   int32(day.Day),
			Date:  openapi_types.Date{Time: first.AddDate(0, 0, day.Day-1)},
			Tasks: tasks,
		})
	}

	// The expert part is stored with every report and shown only to members, so that
	// subscribing unlocks the reports made before.
	if r.IsVIP {
		for _, section := range rep.Expert {
			items := make([]string, 0, len(section.Items))
			for _, item := range section.Items {
				items = append(items, s.text(item, r))
			}
			out.Expert.Sections = append(out.Expert.Sections, apigen.ExpertSection{
				Key:   section.Key,
				Title: s.Catalog.Text(r.Locale, "srv.dx.expert."+section.Key+".title", nil),
				Items: items,
			})
		}
	}
	return out, nil
}
