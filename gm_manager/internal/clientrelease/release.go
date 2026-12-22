package clientrelease

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
)

const (
	ZipManifest = ".90us-update.json"
	Launcher    = "90US 登录器.exe"
	Assist      = "us_extend_dll/usdof_game_assist.dll"
	Tooltip     = "us_extend_dll/usdof_adventure_tooltip.dll"
	MaxManifest = 1 << 20
	MaxZIP      = 32 << 30
	MaxExpanded = 64 << 30
)

type File struct {
	Path string `json:"path"`
	Size int64  `json:"bytes"`
	SHA  string `json:"sha256"`
}
type Target struct {
	Schema  int      `json:"schema"`
	Version string   `json:"version"`
	PVF     string   `json:"pvf_sha256"`
	Exe     string   `json:"exe_sha256"`
	Files   []File   `json:"files"`
	Members []string `json:"members"`
}
type Envelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}
type Package struct {
	Envelope  Envelope `json:"manifest"`
	URL       string   `json:"url"`
	RepairURL string   `json:"repair_url,omitempty"`
	Size      int64    `json:"zip_bytes"`
	SHA       string   `json:"zip_sha256"`
}
type Record struct {
	ID        string  `json:"id"`
	State     string  `json:"state"`
	Created   string  `json:"created"`
	Checked   string  `json:"checked,omitempty"`
	Trial     string  `json:"trial,omitempty"`
	Published string  `json:"published,omitempty"`
	Previous  string  `json:"previous_id,omitempty"`
	Paused    string  `json:"paused,omitempty"`
	Title     string  `json:"title"`
	Notice    string  `json:"notice"`
	Package   Package `json:"package"`
}

var (
	lowerSHA   = regexp.MustCompile("^[0-9a-f]{64}$")
	versionID  = regexp.MustCompile("^[A-Za-z0-9._-]{1,64}$")
	deviceName = regexp.MustCompile("(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])([.]|$)")
)

func IsSHA(value string) bool { return lowerSHA.MatchString(value) }

func ValidPath(value string) bool {
	if len(value) == 0 || len(value) > 230 || path.Clean(value) != value ||
		strings.ContainsAny(value, "\\:<>\"|?*") || strings.HasPrefix(value, "/") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == ".." || part == "." || part == "" || strings.HasSuffix(part, ".") ||
			strings.HasSuffix(part, " ") || deviceName.MatchString(part) {
			return false
		}
		for _, ch := range part {
			if ch < 32 || ch == 127 {
				return false
			}
		}
	}
	return value == Launcher || value == "Script.pvf" || value == "DFO.exe" ||
		strings.HasPrefix(value, "ImagePacks2/") || strings.HasPrefix(value, "us_extend_dll/") ||
		strings.HasPrefix(value, "runtime/auction-index/") || strings.HasPrefix(value, "runtime/server/patches/")
}

func ReadManifest(envelope Envelope) (Target, []byte, error) {
	var target Target
	if len(envelope.Payload) > base64.StdEncoding.EncodedLen(MaxManifest) || len(envelope.Signature) > 1400 {
		return target, nil, errors.New("清单大小超出限制")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(envelope.Payload)
	if err != nil || len(raw) == 0 || len(raw) > MaxManifest {
		return target, nil, errors.New("清单编码无效")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var extra any
	if d.Decode(&target) != nil || d.Decode(&extra) != io.EOF || target.Schema != 3 ||
		!versionID.MatchString(target.Version) || !IsSHA(target.PVF) || !IsSHA(target.Exe) ||
		len(target.Files) == 0 || len(target.Files) > 12000 || len(target.Members) == 0 {
		return target, nil, errors.New("签名目标清单无效")
	}
	files := map[string]File{}
	var total int64
	for _, entry := range target.Files {
		key := strings.ToLower(entry.Path)
		if !ValidPath(entry.Path) || entry.Size < 0 || entry.Size > MaxExpanded-total || !IsSHA(entry.SHA) || files[key].Path != "" {
			return target, nil, errors.New("目标文件路径、摘要或大小无效")
		}
		files[key] = entry
		total += entry.Size
	}
	seen := map[string]bool{}
	for _, name := range target.Members {
		key := strings.ToLower(name)
		if files[key].Path != name || seen[key] {
			return target, nil, errors.New("ZIP 成员与目标清单不匹配")
		}
		seen[key] = true
	}
	if files["script.pvf"].SHA != target.PVF || files[strings.ToLower(Launcher)].Size <= 0 ||
		files[strings.ToLower(Launcher)].Size > 256<<20 || files[Assist].Path == "" || files[Tooltip].Path == "" {
		return target, nil, errors.New("缺少 PVF、登录器或配套组件目标")
	}
	return target, raw, nil
}

func VerifyManifest(envelope Envelope, certificate []byte) (Target, string, error) {
	target, raw, err := ReadManifest(envelope)
	if err != nil {
		return Target{}, "", err
	}
	block, _ := pem.Decode(certificate)
	if block == nil {
		return Target{}, "", errors.New("签名证书不可用")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return Target{}, "", err
	}
	public, ok := cert.PublicKey.(*rsa.PublicKey)
	signature, err := base64.StdEncoding.Strict().DecodeString(envelope.Signature)
	digest := sha256.Sum256(raw)
	message := sha256.Sum256(append([]byte("90US-UPDATE-V1\x00resources\x00"), digest[:]...))
	if !ok || public.N.BitLen() < 2048 || err != nil ||
		rsa.VerifyPSS(public, crypto.SHA256, message[:], signature, &rsa.PSSOptions{SaltLength: 32, Hash: crypto.SHA256}) != nil {
		return Target{}, "", errors.New("客户端发布清单签名无效")
	}
	return target, hex.EncodeToString(digest[:]), nil
}

// ReadZIP verifies all inventory entries and the full archive before the operator imports it.
func ReadZIP(filename string) (Package, Target, error) {
	return readZIP(filename, true)
}

func ReadZIPDeclaration(filename string) (Package, Target, error) {
	return readZIP(filename, false)
}

func readZIP(filename string, verifyMembers bool) (Package, Target, error) {
	var result Package
	var target Target
	file, err := os.Open(filename)
	if err != nil {
		return result, target, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || stat.Size() < 1 || stat.Size() > MaxZIP {
		return result, target, errors.New("ZIP 文件大小无效")
	}
	reader, err := zip.NewReader(file, stat.Size())
	if err != nil {
		return result, target, err
	}
	entries := map[string]*zip.File{}
	for _, entry := range reader.File {
		if _, exists := entries[entry.Name]; exists || entry.Mode()&fs.ModeType != 0 {
			return result, target, errors.New("ZIP 含重复、链接或非常规文件")
		}
		entries[entry.Name] = entry
	}
	entry := entries[ZipManifest]
	if entry == nil || entry.UncompressedSize64 > 2*MaxManifest {
		return result, target, errors.New("ZIP 缺少签名清单")
	}
	manifest, err := entry.Open()
	if err != nil {
		return result, target, err
	}
	raw, err := io.ReadAll(io.LimitReader(manifest, 2*MaxManifest+1))
	manifest.Close()
	if err != nil || json.Unmarshal(raw, &result.Envelope) != nil {
		return result, target, errors.New("无法读取 ZIP 签名清单")
	}
	target, _, err = ReadManifest(result.Envelope)
	if err != nil {
		return result, target, err
	}
	if len(entries) != len(target.Members)+1 {
		return result, target, errors.New("ZIP 成员数不符合签名清单")
	}
	index := map[string]File{}
	for _, row := range target.Files {
		index[row.Path] = row
	}
	for _, name := range target.Members {
		row := index[name]
		entry := entries[name]
		if entry == nil || entry.UncompressedSize64 != uint64(row.Size) {
			return result, target, errors.New("ZIP 文件大小不符：" + name)
		}
		if !verifyMembers {
			continue
		}
		stream, err := entry.Open()
		if err != nil {
			return result, target, err
		}
		h := sha256.New()
		size, err := io.Copy(h, io.LimitReader(stream, row.Size+1))
		stream.Close()
		if err != nil || size != row.Size || hex.EncodeToString(h.Sum(nil)) != row.SHA {
			return result, target, errors.New("ZIP 文件校验失败：" + name)
		}
	}
	h := sha256.New()
	size, err := io.Copy(h, io.NewSectionReader(file, 0, stat.Size()))
	if err != nil || size != stat.Size() {
		return result, target, errors.New("ZIP 读取失败")
	}
	result.Size, result.SHA = size, hex.EncodeToString(h.Sum(nil))
	return result, target, nil
}
