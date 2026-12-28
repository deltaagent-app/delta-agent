package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// uploadFile posts one multipart file field as a person (session and
// Origin) or, with a token, as a run. fields go before the file.
func uploadFile(t *testing.T, client *http.Client, url string, headers map[string]string, name string, data []byte, fields ...string) (int, []byte) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for i := 0; i+1 < len(fields); i += 2 {
		if err := mw.WriteField(fields[i], fields[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(data)
	mw.Close()
	req, err := http.NewRequest(http.MethodPost, url, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw bytes.Buffer
	raw.ReadFrom(resp.Body)
	return resp.StatusCode, raw.Bytes()
}

func (p *person) upload(thread, name string, data []byte, fields ...string) (int, []byte) {
	p.t.Helper()
	var headers map[string]string
	if p.origin != "" {
		headers = map[string]string{"Origin": p.origin}
	}
	return uploadFile(p.t, p.client, p.base+"/api/threads/"+thread+"/files", headers, name, data, fields...)
}

func TestThreadFilesOwnerOnlyAndExplained(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Uploads are read in memory: nothing is spooled to a temporary file.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Orders"}, 201, &th)
	files := "/api/threads/" + th.ID + "/files"
	orders, err := os.ReadFile("../datafile/testdata/orders.csv")
	if err != nil {
		t.Fatal(err)
	}
	code, raw := w.bob.upload(th.ID, "orders.csv", orders)
	var f model.AgentFile
	if code != 201 || json.Unmarshal(raw, &f) != nil || f.Kind != "csv" || f.Profile.Rows != 5 || len(f.Profile.Columns) != 5 {
		t.Fatalf("upload: %d %s", code, raw)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("temporary files left: %v", entries)
	}
	var list struct {
		Files  []model.AgentFile
		Limits struct{ MaxBytes, MaxFiles int } `json:"limits"`
	}
	if code, raw := w.bob.do("GET", files, nil, &list); code != 200 || len(list.Files) != 1 || list.Files[0].ID != f.ID {
		t.Fatalf("list: %d %s", code, raw)
	}
	var view model.AgentFileView
	if code, raw := w.bob.do("GET", files+"/"+f.ID+"?start=2&limit=2", nil, &view); code != 200 ||
		len(view.Preview.Rows) != 2 || !view.Preview.More || view.Preview.Rows[0].N != 2 || view.Preview.Header[0] != "region" {
		t.Fatalf("inspect: %d %s", code, raw)
	}
	if code, raw := w.bob.do("GET", files+"/"+f.ID+"?limit=500", nil, nil); code != 400 {
		t.Fatalf("limit 500: %d %s", code, raw)
	}

	// Another person sees no such thread; a run token is no person at all.
	other := "/api/threads/" + th.ID + "/files"
	for _, path := range []string{other, other + "/" + f.ID} {
		w.ada.wantRefused("GET", path, nil, 404, "not_found")
		agent.wantRefused("GET", path, nil, 403, "human_gate")
	}
	w.ada.wantRefused("DELETE", other+"/"+f.ID, nil, 404, "not_found")
	agent.wantRefused("DELETE", other+"/"+f.ID, nil, 403, "human_gate")
	if code, raw := w.ada.upload(th.ID, "x.csv", orders); code != 404 {
		t.Fatalf("other person uploads: %d %s", code, raw)
	}
	if code, raw := uploadFile(t, http.DefaultClient, agent.base+files, bearer(agent.token), "x.csv", orders); code != 403 || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("run token uploads: %d %s", code, raw)
	}

	// What cannot be read is refused with a reason; what can is kept with
	// its problems explained.
	zip := append([]byte("PK\x03\x04"), []byte("....[Content_Types].xml xl/workbook.xml")...)
	for _, tc := range []struct {
		name   string
		data   []byte
		status int
		code   string
	}{
		{"report.csv", zip, 415, "file_spreadsheet"},
		{"dump.csv", []byte("a,b\n1,\x002\n"), 415, "file_binary"},
		{"latin.txt", []byte("na\xefve\n"), 415, "file_not_utf8"},
		{"empty.csv", []byte("  \n"), 415, "file_empty"},
		{"big.txt", bytes.Repeat([]byte("a\n"), 600_000), 413, "file_too_large"},
	} {
		code, raw := w.bob.upload(th.ID, tc.name, tc.data)
		if code != tc.status || decodeErr(t, raw).Error.Code != tc.code || decodeErr(t, raw).Error.Message == "" {
			t.Errorf("%s: %d %s, want %d %s", tc.name, code, raw, tc.status, tc.code)
		}
	}
	w.bob.wantRefused("POST", files, map[string]string{"file": "a,b"}, 415, "unsupported_media_type")
	var rows strings.Builder
	rows.WriteString("a,b\n")
	for i := range 20_010 {
		fmt.Fprintf(&rows, "%d,%d\n", i, i)
	}
	for name, data := range map[string]string{
		"ragged.csv":    "a,b,c\n1,2,3\n4,5\n6,7,8\n",
		"quotes.csv":    "a,b\n1,\"two\n3,4\n",
		"truncated.csv": rows.String(),
	} {
		var got model.AgentFile
		code, raw := w.bob.upload(th.ID, name, []byte(data))
		if code != 201 || json.Unmarshal(raw, &got) != nil || len(got.Profile.Problems) == 0 {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
	code, raw = w.bob.upload(th.ID, "notes.txt", []byte("hello\n"))
	if code != 201 {
		t.Fatalf("fifth file: %d %s", code, raw)
	}
	w.bob.wantRefused("POST", files, nil, 415, "unsupported_media_type")
	if code, raw := w.bob.upload(th.ID, "sixth.txt", []byte("one too many\n")); code != 409 || decodeErr(t, raw).Error.Code != "file_limit" {
		t.Fatalf("sixth: %d %s", code, raw)
	}

	// Filing a recommendation never takes a file along.
	body := proposalBody(w.atlas.ID, "k1")
	body["file_ids"] = []string{f.ID}
	w.bob.wantRefused("POST", "/api/threads/"+th.ID+"/proposals", body, 400, "invalid_json")
	body = proposalBody(w.atlas.ID, "k1")
	body["proposals"].([]map[string]any)[0]["file_ids"] = []string{f.ID}
	w.bob.wantRefused("POST", "/api/threads/"+th.ID+"/proposals", body, 400, "invalid_json")

	// Removing a file, the thread or the account removes the content.
	if code, raw := w.bob.do("DELETE", files+"/"+f.ID, nil, nil); code != 200 {
		t.Fatalf("delete: %d %s", code, raw)
	}
	w.bob.wantRefused("GET", files+"/"+f.ID, nil, 404, "not_found")
	bobID := w.bob.status().User.ID
	if left, err := w.st.ThreadFileContents(t.Context(), bobID, th.ID); err != nil || len(left) != 4 {
		t.Fatalf("after delete: %d %v", len(left), err)
	}
	threadRequest(t, w.bob, "DELETE", "/"+th.ID, nil, 200, nil)
	if _, err := w.st.ThreadFileContents(t.Context(), bobID, th.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("thread deleted: %v", err)
	}
	var kept model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Kept"}, 201, &kept)
	if code, raw := w.bob.upload(kept.ID, "orders.csv", orders); code != 201 {
		t.Fatalf("upload: %d %s", code, raw)
	}
	if code, raw := w.ada.do("DELETE", "/api/users/"+bobID, nil, nil); code != 200 {
		t.Fatalf("delete account: %d %s", code, raw)
	}
	if _, err := w.st.ThreadFileContents(t.Context(), bobID, kept.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("account deleted: %v", err)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("temporary files left: %v", entries)
	}
}

// A workbook with several sheets is answered with the sheets to pick from;
// sent again with the sheet field, that sheet is attached as its CSV.
func TestThreadFileWorkbookSheet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	w := newMembershipWorld(t)
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Budget"}, 201, &th)
	book, err := os.ReadFile("../datafile/testdata/workbook.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	var choice struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Sheet  string            `json:"sheet"`
				Sheets []model.FileSheet `json:"sheets"`
			} `json:"details"`
		} `json:"error"`
	}
	code, raw := w.bob.upload(th.ID, "budget.xlsx", book)
	if code != 422 || json.Unmarshal(raw, &choice) != nil || choice.Error.Code != "file_sheet_required" || len(choice.Error.Details.Sheets) != 4 ||
		choice.Error.Details.Sheets[0] != (model.FileSheet{Name: "Orders", Rows: 5, Columns: 9}) || !choice.Error.Details.Sheets[3].Hidden {
		t.Fatalf("no sheet: %d %s", code, raw)
	}
	if code, raw = w.bob.upload(th.ID, "budget.xlsx", book, "sheet", "Nope"); code != 422 || json.Unmarshal(raw, &choice) != nil || choice.Error.Details.Sheet != "Nope" {
		t.Fatalf("unknown sheet: %d %s", code, raw)
	}
	if code, raw = w.bob.upload(th.ID, "budget.xlsx", book, "sheet", "Empty"); code != 415 || decodeErr(t, raw).Error.Code != "file_empty" {
		t.Fatalf("empty sheet: %d %s", code, raw)
	}
	var f model.AgentFile
	code, raw = w.bob.upload(th.ID, "budget.xlsx", book, "sheet", "Orders")
	if code != 201 || json.Unmarshal(raw, &f) != nil || f.Name != "budget.xlsx: Orders" || f.Profile.Sheet != "Orders" || f.Profile.Workbook != "xlsx" || f.Profile.Rows != 4 {
		t.Fatalf("sheet: %d %s", code, raw)
	}
	legacy := append([]byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"), make([]byte, 504)...)
	if code, raw = w.bob.upload(th.ID, "old.xls", legacy); code != 415 || decodeErr(t, raw).Error.Code != "file_spreadsheet" {
		t.Fatalf("damaged xls: %d %s", code, raw)
	}
	if book, err = os.ReadFile("../datafile/testdata/workbook.xls"); err != nil {
		t.Fatal(err)
	}
	code, raw = w.bob.upload(th.ID, "old.xls", book, "sheet", "Notes")
	if code != 201 || json.Unmarshal(raw, &f) != nil || f.Name != "old.xls: Notes" || f.Profile.Workbook != "xls" || f.Profile.Rows != 2 {
		t.Fatalf("xls: %d %s", code, raw)
	}
}
