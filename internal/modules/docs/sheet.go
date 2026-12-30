package docs

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	sharedreports "github.com/Bengo-Hub/reports"
	"github.com/xuri/excelize/v2"

	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Sheet is what a page wants on paper or in a file: a roster, a month sheet, a staff list. The page
// sends the tables it shows, so a print-out always has the columns and filters of the screen.
type Sheet struct {
	Title    string       `json:"title"`
	Subtitle string       `json:"subtitle"`
	Meta     [][2]string  `json:"meta"`  // label and value rows beside the company, such as the period
	Notes    []string     `json:"notes"` // paragraphs under the tables, such as a legend
	Tables   []SheetTable `json:"tables"`
}

// SheetTable is one table of a sheet; in Excel it gets a sheet of its own.
type SheetTable struct {
	Title   string        `json:"title"`
	Columns []SheetColumn `json:"columns"`
	Rows    [][]string    `json:"rows"`
	Total   []string      `json:"total"`
}

// SheetColumn is a column. Width is relative to the other columns (1 when left out).
type SheetColumn struct {
	Header string  `json:"header"`
	Width  float64 `json:"width"`
	Center bool    `json:"center"`
	Number bool    `json:"number"` // right aligned, and a real number in Excel
}

// SheetBrand is the company on the letterhead. Now is the time on its clock.
type SheetBrand struct {
	Name, Address, LogoURL, PrimaryColor string
	Now                                  time.Time
}

const (
	maxSheetTables  = 30
	maxSheetColumns = 60
	maxSheetRows    = 5000
	maxSheetTitle   = 60 // longer titles run into the logo
	// portraitColumns is how many columns still read well on an upright page.
	portraitColumns = 6
)

func (s *Sheet) validate() error {
	if s.Title = strings.TrimSpace(s.Title); s.Title == "" {
		return refuse.Because("Give the print-out a title.")
	}
	if r := []rune(s.Title); len(r) > maxSheetTitle {
		s.Title = string(r[:maxSheetTitle])
	}
	if len(s.Tables) == 0 || len(s.Tables) > maxSheetTables {
		return refuse.Because("A print-out has 1 to %d tables.", maxSheetTables)
	}
	rows := 0
	for _, t := range s.Tables {
		if len(t.Columns) == 0 || len(t.Columns) > maxSheetColumns {
			return refuse.Because("A table has 1 to %d columns.", maxSheetColumns)
		}
		rows += len(t.Rows)
	}
	if rows > maxSheetRows {
		return refuse.Because("A print-out holds at most %d rows. Choose a shorter period or a filter.", maxSheetRows)
	}
	return nil
}

// GenerateSheet renders a sheet as PDF, Excel or CSV through the platform's shared report engine.
func GenerateSheet(s Sheet, brand SheetBrand, format Format) ([]byte, string, error) {
	if err := s.validate(); err != nil {
		return nil, "", err
	}
	r := &sharedreports.Report{
		Title: s.Title, Subtitle: s.Subtitle, Meta: s.Meta, GeneratedAt: orNow(brand.Now),
		TenantName: brand.Name, Address: brand.Address, PrimaryColor: brand.PrimaryColor,
	}
	for _, t := range s.Tables {
		r.Sections = append(r.Sections, t.section(format))
		r.Landscape = r.Landscape || len(t.Columns) > portraitColumns
	}
	if len(s.Notes) > 0 {
		r.Sections = append(r.Sections, sharedreports.Section{Kind: sharedreports.SectionProse, Paragraphs: s.Notes})
	}
	switch format {
	case FormatPDF:
		r.LogoPNG, r.LogoType = fetchLogoBytes(brand.LogoURL)
		return sharedreports.Generate(r, sharedreports.FormatPDF)
	case FormatCSV:
		return sharedreports.Generate(r, sharedreports.FormatCSV)
	case FormatXLSX:
		body, mime, err := sharedreports.Generate(r, sharedreports.FormatXLSX)
		if err != nil {
			return nil, "", err
		}
		body, err = openOnFirstTable(body)
		return body, mime, err
	default:
		return nil, "", fmt.Errorf("unsupported sheet format: %q", format)
	}
}

func (t SheetTable) section(format Format) sharedreports.Section {
	s := sharedreports.Section{Kind: sharedreports.SectionTable, Title: t.Title}
	for _, c := range t.Columns {
		col := sharedreports.Column{Header: c.Header, Weight: c.Width, Money: c.Number}
		if c.Center {
			col.Align = "C"
		}
		s.Columns = append(s.Columns, col)
	}
	cells := func(row []string, bold bool) []sharedreports.Cell {
		out := make([]sharedreports.Cell, len(t.Columns))
		for i := range out {
			if i < len(row) {
				out[i] = sharedreports.Cell{Text: row[i], Bold: bold}
				if format == FormatCSV {
					out[i].Text = plainCSV(row[i])
				}
			}
		}
		return out
	}
	for _, row := range t.Rows {
		s.Rows = append(s.Rows, cells(row, false))
	}
	if len(t.Total) > 0 {
		s.Total = cells(t.Total, true)
	}
	return s
}

// plainCSV keeps a typed text that looks like a formula from running when a spreadsheet opens the file.
func plainCSV(v string) string {
	if strings.HasPrefix(v, "=") || strings.HasPrefix(v, "@") {
		return "'" + v
	}
	return v
}

// openOnFirstTable makes a workbook open on its first table instead of the summary sheet.
func openOnFirstTable(body []byte) ([]byte, error) {
	f, err := excelize.OpenReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("docs: open sheet: %w", err)
	}
	defer func() { _ = f.Close() }()
	f.SetActiveSheet(1)
	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("docs: write sheet: %w", err)
	}
	return buf.Bytes(), nil
}
