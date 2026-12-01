package snoop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The private store of speakers' raw cut-outs (bridge.RawStore), for Snort:
// the picture after the AI edit and the edge clean-up, before the brand
// circle, full size with a see-through background. It lives on Mark's Drive
// in a folder Snoop's connection made itself ("Snort raw headshots", one
// subfolder per brand), never shared. Drive's drive.file scope only sees
// files the app made, so the folder may be moved anywhere on Drive (into
// "Claude (private)") and keeps working.

const rawFolderName = "Snort raw headshots"

type rawFolders struct {
	Root   string            `json:"root,omitempty"`
	Brands map[string]string `json:"brands,omitempty"`
}

var rawMu sync.Mutex

func (s *Server) rawPath() string { return filepath.Join(s.cfg.DataDir, "snoop", "raw-folders.json") }

func (s *Server) rawFoldersLoad() rawFolders {
	var f rawFolders
	if b, err := os.ReadFile(s.rawPath()); err == nil {
		json.Unmarshal(b, &f)
	}
	if f.Brands == nil {
		f.Brands = map[string]string{}
	}
	return f
}

func (s *Server) rawFoldersSave(f rawFolders) {
	b, _ := json.MarshalIndent(f, "", "  ")
	os.WriteFile(s.rawPath(), b, 0o600)
}

// RawReady says why the store can't be used, "" when it can.
func (s *Server) RawReady() string {
	if s.google.Connected() == "" {
		return "Connect Google in Snoop first."
	}
	return s.google.NeedsReconnect()
}

func (s *Server) driveFolder(name, parent string) (string, error) {
	meta := map[string]any{"name": name, "mimeType": "application/vnd.google-apps.folder"}
	if parent != "" {
		meta["parents"] = []string{parent}
	}
	var f struct {
		ID string `json:"id"`
	}
	if err := s.google.sendJSON("POST", driveAPI+"/files", meta, &f); err != nil {
		return "", err
	}
	return f.ID, nil
}

// brandFolder returns the brand's folder, making the folders once (and
// again if they were deleted on Drive).
func (s *Server) brandFolder(brand string) (string, error) {
	rawMu.Lock()
	defer rawMu.Unlock()
	f := s.rawFoldersLoad()
	alive := func(id string) bool {
		if id == "" {
			return false
		}
		var m struct {
			Trashed bool `json:"trashed"`
		}
		return s.google.getJSON(driveAPI+"/files/"+url.PathEscape(id)+"?fields=trashed", &m) == nil && !m.Trashed
	}
	if !alive(f.Root) {
		id, err := s.driveFolder(rawFolderName, "")
		if err != nil {
			return "", fmt.Errorf("creating the %s folder on Drive: %w", rawFolderName, err)
		}
		f = rawFolders{Root: id, Brands: map[string]string{}}
	}
	if !alive(f.Brands[brand]) {
		id, err := s.driveFolder(brand, f.Root)
		if err != nil {
			return "", err
		}
		f.Brands[brand] = id
	}
	s.rawFoldersSave(f)
	return f.Brands[brand], nil
}

type driveFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// findRawFile looks for name.png in any brand folder of the store.
func (s *Server) findRawFile(name string) (driveFile, bool, error) {
	f := s.rawFoldersLoad()
	if f.Root == "" || len(f.Brands) == 0 {
		return driveFile{}, false, nil
	}
	var parents []string
	for _, id := range f.Brands {
		parents = append(parents, "'"+id+"' in parents")
	}
	q := "name = '" + strings.ReplaceAll(strings.ReplaceAll(name, `\`, `\\`), "'", `\'`) + ".png' and trashed = false and (" + strings.Join(parents, " or ") + ")"
	var r struct {
		Files []driveFile `json:"files"`
	}
	if err := s.google.getJSON(driveAPI+"/files?"+url.Values{"q": {q}, "fields": {"files(id,name)"}, "pageSize": {"5"}}.Encode(), &r); err != nil {
		return driveFile{}, false, err
	}
	if len(r.Files) == 0 {
		return driveFile{}, false, nil
	}
	return r.Files[0], true, nil
}

// FindRaw returns a speaker's raw cut-out, if the store has one.
func (s *Server) FindRaw(name string) ([]byte, bool, error) {
	if r := s.RawReady(); r != "" {
		return nil, false, fmt.Errorf("%s", r)
	}
	file, ok, err := s.findRawFile(name)
	if err != nil || !ok {
		return nil, false, err
	}
	data, err := s.google.do("GET", driveAPI+"/files/"+url.PathEscape(file.ID)+"?alt=media", "", nil)
	return data, err == nil, err
}

// SaveRaw stores (or replaces) name.png in the brand's folder.
func (s *Server) SaveRaw(brand, name string, png []byte) error {
	if r := s.RawReady(); r != "" {
		return fmt.Errorf("%s", r)
	}
	folder, err := s.brandFolder(brand)
	if err != nil {
		return err
	}
	if file, ok, err := s.findRawFile(name); err == nil && ok {
		_, err := s.google.do("PATCH", uploadAPI+"/files/"+url.PathEscape(file.ID)+"?uploadType=media", "image/png", bytes.NewReader(png))
		return err
	}
	meta, _ := json.Marshal(map[string]any{"name": name + ".png", "mimeType": "image/png", "parents": []string{folder}})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json; charset=UTF-8"}})
	part.Write(meta)
	part, _ = mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"image/png"}})
	part.Write(png)
	mw.Close()
	_, err = s.google.do("POST", uploadAPI+"/files?uploadType=multipart", "multipart/related; boundary="+mw.Boundary(), &body)
	return err
}
