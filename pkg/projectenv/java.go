package projectenv

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

var (
	javaVersion       = regexp.MustCompile(`(?m)^(?:openjdk|java) version "(?:1\.)?(\d+(?:[._]\d+)*(?:[-+][\w.]+)?)"`)
	javaHomeLine      = regexp.MustCompile(`(?m)^\s*java\.home\s*=\s*(.+)$`)
	mavenVersion      = regexp.MustCompile(`(?m)^Apache Maven (\d+\.\d+\.\d+(?:-[\w.-]+)?)`)
	gradleVersion     = regexp.MustCompile(`(?m)^Gradle (\d+\.\d+(?:\.\d+)?(?:-[\w.-]+)?)`)
	gradleArchive     = regexp.MustCompile(`gradle-(\d+\.\d+(?:\.\d+)?(?:-[\w.-]+)?)-(?:bin|all)\.zip`)
	gradleInclude     = regexp.MustCompile(`(?m)^\s*include\s*(?:\(([^)]*)\)|([^\r\n]*))`)
	gradleProject     = regexp.MustCompile(`["'](:?[\w.-]+(?::[\w.-]+)*)["']`)
	javaMajor         = regexp.MustCompile(`^(?:1\.)?(\d+)(?:[._+\-]|$)`)
	gradleForJava11   = semver.MustParse("5.0.0")
	gradleForJava17   = semver.MustParse("7.3.0")
	gradleForJava21   = semver.MustParse("8.5.0")
	gradleRequiring17 = semver.MustParse("9.0.0")
)

//go:embed resolve.gradle
var resolveGradle string

func gradleMembers(root string) ([]string, error) {
	var members []string
	for _, name := range []string{"settings.gradle", "settings.gradle.kts"} {
		if err := readOptional(filepath.Join(root, name), func(data []byte) error {
			for _, include := range gradleInclude.FindAllStringSubmatch(string(data), -1) {
				for _, member := range gradleProject.FindAllStringSubmatch(include[1]+include[2], -1) {
					path := strings.ReplaceAll(strings.TrimPrefix(member[1], ":"), ":", string(filepath.Separator))
					members = append(members, filepath.Join(root, path))
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return members, nil
}

func (s *setup) installJava(ctx context.Context, maven, gradleBuild bool) error {
	if !maven && !gradleBuild {
		return nil
	}
	project := s.project
	gradle, err := project.gradleRelease()
	if err != nil {
		return err
	}
	major, err := project.jdkMajor(gradle)
	if err != nil {
		return err
	}
	java, err := s.tool(ctx, toolSpec{
		name: "java", registry: fmt.Sprintf("openjdk%d", major), constraint: strconv.Itoa(major),
		pattern: javaVersion, args: []string{"-XshowSettings:properties", "-version"},
	})
	if err != nil {
		return err
	}
	s.result.Environment.Set["JAVA_HOME"] = java.home
	java.Path = filepath.Join(java.home, "bin", "java")
	s.prependPath(filepath.Dir(java.Path))
	s.record(java)
	if maven {
		if err := s.installMaven(ctx, major); err != nil {
			return err
		}
	}
	if gradleBuild {
		return s.installGradle(ctx, major)
	}
	return nil
}

func javaHome(binary, output string) (string, error) {
	if match := javaHomeLine.FindStringSubmatch(output); len(match) == 2 {
		home := strings.TrimSpace(match[1])
		if filepath.IsAbs(home) && isExecutable(filepath.Join(home, "bin", "javac")) {
			return home, nil
		}
		if filepath.Base(home) == "jre" && isExecutable(filepath.Join(filepath.Dir(home), "bin", "javac")) {
			return filepath.Dir(home), nil
		}
	}
	return "", fmt.Errorf("%s does not report a JDK with javac", binary)
}

func (p project) jdkMajor(gradle *semver.Version) (int, error) {
	major := 0
	set := func(value string) error {
		match := javaMajor.FindStringSubmatch(strings.TrimSpace(value))
		if len(match) != 2 {
			return fmt.Errorf("invalid Java version %q", value)
		}
		requested, err := strconv.Atoi(match[1])
		if err != nil {
			return err
		}
		if major != 0 && major != requested {
			return fmt.Errorf("requested Java %d conflicts with Java %d in %s", requested, major, p.root)
		}
		major = requested
		return nil
	}
	if err := readOptional(filepath.Join(p.root, ".java-version"), func(data []byte) error {
		return set(string(data))
	}); err != nil {
		return 0, err
	}
	if err := readOptional(filepath.Join(p.root, "gradle", "gradle-daemon-jvm.properties"), func(data []byte) error {
		if value := property(data, "toolchainVersion"); value != "" {
			return set(value)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if p.maven != nil && javaMajor.MatchString(strings.TrimSpace(p.maven.Properties.JavaVersion)) {
		if err := set(p.maven.Properties.JavaVersion); err != nil {
			return 0, err
		}
	}
	if major == 0 {
		major = 17
		if gradle != nil && gradle.LessThan(gradleForJava17) {
			major = 11
			if gradle.LessThan(gradleForJava11) {
				major = 8
			}
		}
	}
	if gradle != nil && ((major < 17 && !gradle.LessThan(gradleRequiring17)) ||
		(major == 17 && gradle.LessThan(gradleForJava17)) || (major == 21 && gradle.LessThan(gradleForJava21)) ||
		(major == 11 && gradle.LessThan(gradleForJava11))) {
		return 0, fmt.Errorf("project %s requires Gradle %s, which cannot run on Java %d", p.root, gradle, major)
	}
	return major, nil
}

func (p project) gradleRelease() (*semver.Version, error) {
	if !p.gradle {
		return nil, nil
	}
	var version *semver.Version
	path := filepath.Join(p.root, "gradle", "wrapper", "gradle-wrapper.properties")
	err := readOptional(path, func(data []byte) error {
		match := gradleArchive.FindStringSubmatch(property(data, "distributionUrl"))
		if len(match) != 2 {
			return fmt.Errorf("distributionUrl does not identify a Gradle version")
		}
		var err error
		version, err = semver.NewVersion(match[1])
		return err
	})
	return version, err
}

func property(data []byte, key string) string {
	for _, line := range strings.Split(string(data), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(name) == key {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (s *setup) javaBuildTool(ctx context.Context, wrapper string, spec toolSpec) (Tool, error) {
	path := filepath.Join(s.project.root, wrapper)
	if found, err := exists(path); err != nil {
		return Tool{}, err
	} else if found {
		if !isExecutable(path) {
			return Tool{}, fmt.Errorf("project wrapper %s is not executable", path)
		}
		// Maven's wrapper uses the project directory to find .mvn.
		cmd := s.command(ctx, s.project.root, path, "--version")
		output, err := cmd.CombinedOutput()
		if err != nil {
			return Tool{}, fmt.Errorf("check %s: %w: %s", path, err, strings.TrimSpace(string(output)))
		}
		match := spec.pattern.FindStringSubmatch(string(output))
		if len(match) != 2 {
			return Tool{}, fmt.Errorf("cannot read %s version from output of %s", spec.name, path)
		}
		return Tool{Name: spec.name, Version: match[1], Path: path}, nil
	}
	tool, err := s.tool(ctx, spec)
	if err == nil {
		s.prependPath(filepath.Dir(tool.Path))
	}
	return tool, err
}

func (s *setup) installMaven(ctx context.Context, major int) error {
	spec := toolSpec{name: "mvn", registry: "maven-apache", pattern: mavenVersion}
	if major < 17 {
		spec.constraint = "<4.0.0"
	}
	maven, err := s.javaBuildTool(ctx, "mvnw", spec)
	if err != nil {
		return err
	}
	s.record(maven)
	return s.run(ctx, s.project.root, maven.Path, "--batch-mode", "dependency:go-offline")
}

func (s *setup) installGradle(ctx context.Context, major int) error {
	spec := toolSpec{name: "gradle", registry: "gradle", pattern: gradleVersion}
	if major < 17 {
		spec.constraint = "<9.0.0"
	} else if major == 21 {
		spec.constraint = ">=8.5.0"
	} else {
		spec.constraint = ">=7.3.0"
	}
	gradle, err := s.javaBuildTool(ctx, "gradlew", spec)
	if err != nil {
		return err
	}
	s.record(gradle)
	if err := os.MkdirAll(s.store, 0755); err != nil {
		return err
	}
	file, err := os.CreateTemp(s.store, "deps-use-*.gradle")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.WriteString(resolveGradle)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return fmt.Errorf("write Gradle initialization script: %w", errors.Join(writeErr, closeErr))
	}
	args := []string{"--console=plain", "--init-script", file.Name(), "depsUseResolveExternalArtifacts"}
	version, err := semver.NewVersion(gradle.Version)
	if err != nil {
		return err
	}
	if !version.LessThan(semver.MustParse("6.6.0")) {
		args = append([]string{"--no-configuration-cache"}, args...)
	}
	return s.run(ctx, s.project.root, gradle.Path, args...)
}
