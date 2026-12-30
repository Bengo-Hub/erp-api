package docs

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

func rosterSheet() Sheet {
	days := []string{"Mon 28 Dec", "Tue 29 Dec", "Wed 30 Dec", "Thu 31 Dec", "Fri 1 Jan", "Sat 2 Jan", "Sun 3 Jan"}
	t := SheetTable{Title: "Week 1", Columns: []SheetColumn{{Header: "Name", Width: 1.6}}}
	for _, d := range days {
		t.Columns = append(t.Columns, SheetColumn{Header: d, Center: true})
	}
	t.Columns = append(t.Columns, SheetColumn{Header: "Hours", Width: 0.6, Number: true})
	for _, name := range []string{"Amina Demo", "Barasa Demo", "=Formula Demo"} {
		t.Rows = append(t.Rows, []string{name, "Morning 07:30-15:30", "Straight day 07:30-22:30", "Off", "Evening 13:00-22:30", "Evening 13:00-22:30", "Off", "Off", "49.5"})
	}
	return Sheet{Title: "Weekly rota", Subtitle: "Repeats every 7 days", Meta: [][2]string{{"From", "28 December 2026"}},
		Notes: []string{"Morning: 07:30 to 15:30. Evening: 13:00 to 22:30."}, Tables: []SheetTable{t}}
}

func TestGenerateSheet(t *testing.T) {
	company := time.FixedZone("EAT", 3*60*60)
	brand := SheetBrand{Name: "Demo Cafe", Address: "Main Street, Busia", PrimaryColor: "#8E2C76",
		Now: time.Date(2026, 12, 29, 22, 30, 0, 0, time.UTC).In(company)}

	pdf, mime, err := GenerateSheet(rosterSheet(), brand, FormatPDF)
	if err != nil || mime != MimePDF || !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Fatalf("pdf: %d bytes, %s, %v", len(pdf), mime, err)
	}
	if !bytes.Contains(pdf, []byte("D:20261230013000")) {
		t.Error("the file is not dated on the company's clock (30 December, 01:30)")
	}
	if out := os.Getenv("SHEET_PREVIEW"); out != "" {
		_ = os.WriteFile(out, pdf, 0o644)
	}

	csv, _, err := GenerateSheet(rosterSheet(), brand, FormatCSV)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Weekly rota", "Name,Mon 28 Dec,", "Amina Demo,Morning 07:30-15:30,", "'=Formula Demo,"} {
		if !strings.Contains(string(csv), want) {
			t.Errorf("csv misses %q:\n%s", want, csv)
		}
	}

	book, _, err := GenerateSheet(rosterSheet(), brand, FormatXLSX)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(book))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if got := f.GetSheetName(f.GetActiveSheetIndex()); got != "Week 1" {
		t.Errorf("workbook opens on %q, want the first table", got)
	}
	if got, _ := f.GetCellValue("Week 1", "A2"); got != "Amina Demo" {
		t.Errorf("A2 = %q", got)
	}
	if kind, _ := f.GetCellType("Week 1", "I2"); kind != excelize.CellTypeUnset && kind != excelize.CellTypeNumber {
		t.Errorf("hours are stored as %v, want a number", kind)
	}
}

func TestGenerateSheetRefuses(t *testing.T) {
	many := rosterSheet()
	many.Tables[0].Rows = make([][]string, maxSheetRows+1)
	for name, s := range map[string]Sheet{
		"no title":   {Tables: rosterSheet().Tables},
		"no table":   {Title: "Empty"},
		"no columns": {Title: "Empty", Tables: []SheetTable{{Title: "A"}}},
		"too long":   many,
	} {
		var refused *refuse.Error
		if _, _, err := GenerateSheet(s, SheetBrand{}, FormatCSV); !errors.As(err, &refused) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}
}
