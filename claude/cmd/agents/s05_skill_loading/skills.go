package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Skill struct {
	Name string
	Meta map[string]string
	Body string
	Path string
}

type SkillLoader struct {
	skillsDir string
	skills    map[string]Skill
}

func NewSkillLoader(skillsDir string) *SkillLoader {
	loader := &SkillLoader{
		skillsDir: skillsDir,
		skills:    map[string]Skill{},
	}
	loader.loadAll()
	return loader
}

func (s *SkillLoader) loadAll() {
	if _, err := os.Stat(s.skillsDir); err != nil {
		return
	}
	paths := make([]string, 0)
	_ = filepath.WalkDir(s.skillsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == "SKILL.md" {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		meta, body := parseFrontmatter(string(data))
		name := meta["name"]
		if name == "" {
			name = filepath.Base(filepath.Dir(path))
		}
		s.skills[name] = Skill{
			Name: name,
			Meta: meta,
			Body: body,
			Path: path,
		}
	}
}

func parseFrontmatter(text string) (map[string]string, string) {
	re := regexp.MustCompile(`(?s)^---\n(.*?)\n---\n?(.*)$`)
	matches := re.FindStringSubmatch(text)
	if len(matches) != 3 {
		return map[string]string{}, text
	}
	meta := parseSimpleYAML(matches[1])
	return meta, strings.TrimSpace(matches[2])
}

func parseSimpleYAML(text string) map[string]string {
	meta := map[string]string{}
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		value = strings.Trim(value, `"'`)
		meta[key] = value
	}
	return meta
}

func (s *SkillLoader) GetDescriptions() string {
	if len(s.skills) == 0 {
		return "(no skills available)"
	}
	names := make([]string, 0, len(s.skills))
	for name := range s.skills {
		names = append(names, name)
	}
	sort.Strings(names)

	lines := make([]string, 0, len(names))
	for _, name := range names {
		skill := s.skills[name]
		desc := skill.Meta["description"]
		if desc == "" {
			desc = "No description"
		}
		tags := skill.Meta["tags"]
		line := fmt.Sprintf("  - %s: %s", name, desc)
		if tags != "" {
			line += fmt.Sprintf(" [%s]", tags)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func (s *SkillLoader) GetContent(name string) string {
	skill, ok := s.skills[name]
	if !ok {
		names := make([]string, 0, len(s.skills))
		for key := range s.skills {
			names = append(names, key)
		}
		sort.Strings(names)
		return fmt.Sprintf("Error: Unknown skill '%s'. Available: %s", name, strings.Join(names, ", "))
	}
	return fmt.Sprintf("<skill name=\"%s\">\n%s\n</skill>", name, skill.Body)
}
