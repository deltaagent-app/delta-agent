# Test data

- `orders.csv`: a small CSV whose totals were added up by hand.
- `workbook.fods`: the source of the workbook fixtures, a flat OpenDocument
  spreadsheet written by hand. Four sheets: Orders (dates, a date-time, a
  merged range, formulas with saved results, a #DIV/0! error, a percentage,
  a time, a two-line cell, text starting with =), Notes (one column),
  Empty and Archive (hidden).
- `workbook.xlsx`, `workbook.xls`, `workbook.ods`: `workbook.fods` saved by LibreOffice:

  ```sh
  soffice --headless --calc --convert-to xlsx workbook.fods
  soffice --headless --calc --convert-to xls workbook.fods
  soffice --headless --calc --convert-to ods workbook.fods
  ```

- `workbook-<sheet>.csv`: each sheet as the CSV a spreadsheet exports
  with raw values (LibreOffice's export with "Save cell contents as shown"
  off, except that dates, times and percentages are written ISO and raw
  rather than in the locale's format). Reading a sheet of each workbook
  must give exactly this text.
