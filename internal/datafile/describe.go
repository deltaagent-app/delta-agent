package datafile

import (
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// Describe words a problem for the model, which reads English. The panel
// words the same codes for the person through its own messages.
func Describe(p model.FileProblem) string {
	switch p.Code {
	case ProblemRaggedRows:
		return fmt.Sprintf("%d rows have a different number of cells than the header's %d; the first is row %d (line %d) with %d. Missing cells count as missing values.",
			p.Count, p.Expected, p.Row, p.Line, p.Got)
	case ProblemBadQuotes:
		return fmt.Sprintf("A quote near line %d is out of place or never closed. The file was read leniently, so cells from there on may be split or merged wrongly.", p.Line)
	case ProblemRowsTruncated:
		return fmt.Sprintf("Only the first %d of %d rows were analysed; the profile covers those rows only.", p.Limit, p.Count)
	case ProblemColumnsTruncated:
		return fmt.Sprintf("Only the first %d of %d columns were read.", p.Limit, p.Count)
	case ProblemNoHeader:
		return "The first row looked like data, so it is row 1 and the columns are named column 1, column 2 and so on."
	case ProblemBlankHeader:
		return fmt.Sprintf("%d columns have no name in the header and are named by position.", p.Count)
	case ProblemDuplicateHeader:
		return fmt.Sprintf("%d column names repeat an earlier one and have a number added.", p.Count)
	case ProblemNoRows:
		return "The file has a header but no data rows."
	case ProblemFormulaCells:
		return fmt.Sprintf("%d cells start with =, +, - or @. They are text; nothing calculated them.", p.Count)
	case ProblemControlChars:
		return fmt.Sprintf("%d control characters are kept as text.", p.Count)
	case ProblemReadAsText:
		return "The name says CSV, but no consistent columns were found, so it is read as plain text."
	case ProblemReadAsTable:
		return "The content has consistent columns, so it is read as a CSV table."
	case ProblemAmbiguousNumbers:
		return fmt.Sprintf("%s %s numbers such as 1.500, where the dot may group thousands (1500) or mark decimals (1.5). They were kept as text and not totalled: ask which is meant before calculating with them.",
			columnList(p.Columns), plural(len(p.Columns), "holds", "hold"))
	case ProblemMergedCells:
		return fmt.Sprintf("%d merged ranges, the first at %s, keep their value in their first cell only; the other cells of each range are empty.", p.Count, p.Cell)
	case ProblemErrorCells:
		return fmt.Sprintf("%d cells hold a spreadsheet error such as #DIV/0! or #N/A, the first at %s. They are text, so their column has no total.", p.Count, p.Cell)
	case ProblemFormulaNoValue:
		return fmt.Sprintf("%d formula cells, the first at %s, have no result saved in the workbook, so they are empty. Nothing calculated them.", p.Count, p.Cell)
	default:
		return p.Code
	}
}

// columnList names up to five columns, each cut short, for the model.
func columnList(names []string) string {
	const shown = 5
	quoted := make([]string, 0, min(len(names), shown))
	for _, name := range names[:min(len(names), shown)] {
		cut, _ := Cut(name, 60)
		quoted = append(quoted, fmt.Sprintf("%q", cut))
	}
	list := strings.Join(quoted, ", ")
	if len(names) > shown {
		list += fmt.Sprintf(" and %d more", len(names)-shown)
	}
	return plural(len(names), "Column ", "Columns ") + list
}

func plural(n int, one, other string) string {
	if n == 1 {
		return one
	}
	return other
}
