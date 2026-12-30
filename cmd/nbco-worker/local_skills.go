package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/pb33f/go-yaml"
	"github.com/zdypro888/nbco/textfmt"
)

// Local Agent Skills are an opt-in, immutable snapshot of files trusted by
// this machine's operator. Discovery never invokes a program. The hub sees a
// label, not an installation path or a directory tree.
const localSkillDir = taskIORelDir + "/skills"

type localSkill struct {
	name, description, digest string
	files                     []skillFile
}
type skillFile struct {
	name string
	data []byte
	mode fs.FileMode
}

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func loadLocalSkills(paths []string) ([]localSkill, error) {
	if len(paths) > 16 {
		return nil, errors.New("skill_paths 最多指定 16 个技能目录")
	}
	var skills []localSkill
	var problems []error
	seen := map[string]bool{}
	for i, dir := range paths {
		s, err := readLocalSkill(dir)
		if err == nil && seen[s.name] {
			err = errors.New("技能名重复")
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("skill_paths[%d] 未启用，%w", i, err))
			continue
		}
		seen[s.name] = true
		skills = append(skills, s)
	}
	return skills, errors.Join(problems...)
}

func readLocalSkill(dir string) (localSkill, error) {
	var s localSkill
	if !filepath.IsAbs(dir) {
		return s, errors.New("请指定包含 SKILL.md 的绝对目录")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return s, err
	}
	defer root.Close()
	sum := sha256.New()
	remaining := int64(1 << 20)
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		top, _, _ := strings.Cut(rel, "/")
		if strings.HasPrefix(d.Name(), ".") || (rel != "SKILL.md" && top != "scripts" && top != "references" && top != "assets") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() || len(s.files) >= 64 {
			return errors.New("仅支持最多 64 个普通文件，不接受链接")
		}
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("技能文件不可读")
		}
		data, err := io.ReadAll(io.LimitReader(f, remaining+1))
		if err != nil {
			return err
		}
		remaining -= int64(len(data))
		if remaining < 0 {
			return errors.New("单个技能文件合计不能超过 1 MiB")
		}
		if rel == "SKILL.md" {
			if err := s.parseManifest(data, filepath.Base(filepath.Clean(dir))); err != nil {
				return err
			}
		}
		mode := fs.FileMode(0600)
		if top == "scripts" && info.Mode()&0100 != 0 {
			mode = 0700
		}
		s.files = append(s.files, skillFile{rel, data, mode})
		fmt.Fprintf(sum, "%q:%d:%d:", rel, mode, len(data))
		sum.Write(data)
		return nil
	})
	if err != nil {
		return localSkill{}, err
	}
	if s.name == "" {
		return s, errors.New("缺少 SKILL.md")
	}
	s.digest = fmt.Sprintf("%x", sum.Sum(nil))
	return s, nil
}

func (s *localSkill) parseManifest(data []byte, base string) error {
	if len(data) > 64<<10 || !utf8.Valid(data) {
		return errors.New("SKILL.md 需要是 64 KiB 内的 UTF-8 文本")
	}
	doc := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	rest, open := strings.CutPrefix(doc, "---\n")
	header, body, closeOK := strings.Cut(rest, "\n---\n")
	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if !open || !closeOK || strings.TrimSpace(body) == "" || yaml.Load([]byte(header), &meta) != nil {
		return errors.New("SKILL.md 需要 YAML 头和正文")
	}
	if meta.Name != base || len(meta.Name) > 64 || !skillName.MatchString(meta.Name) {
		return errors.New("name 需与目录同名，使用小写英文、数字或单连字符，最多 64 字符")
	}
	desc := strings.Join(strings.Fields(meta.Description), " ")
	if desc == "" || utf8.RuneCountInString(desc) > 1024 || textfmt.RedactSecrets(desc) != desc {
		return errors.New("description 需为 1 至 1024 字符的无凭据说明")
	}
	s.name, s.description = meta.Name, desc
	return nil
}

// Stage outside artifacts. Never overwrite anything created by a previous
// process, nor remove a directory unless we created it ourselves.
func (r *Run) stageLocalSkills(dir string, skills []localSkill) (func(), error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if err = root.Mkdir(localSkillDir, 0700); err != nil {
		root.Close()
		return nil, err
	}
	cleanup := func() {
		r.localSkills = nil
		if err := root.RemoveAll(localSkillDir); err != nil {
			log.Printf("任务 #%d 清理本地技能失败，%v", r.ID, err)
		}
		_ = root.Close()
	}
	for _, s := range skills {
		for _, item := range s.files {
			dest := path.Join(localSkillDir, s.name, item.name)
			if err = root.MkdirAll(path.Dir(dest), 0700); err != nil {
				cleanup()
				return nil, err
			}
			f, err := root.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, item.mode)
			if err != nil {
				cleanup()
				return nil, err
			}
			_, err = f.Write(item.data)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				cleanup()
				return nil, err
			}
		}
	}
	r.localSkills = skills
	return cleanup, nil
}
