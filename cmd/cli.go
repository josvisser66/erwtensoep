package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func init() { rootCmd.AddCommand(cliCmd) }

var cliCmd = &cobra.Command{
	Use:   "cli",
	Short: "Browse an archive with an interactive Unix-style shell",
	Long: "Browse archived files using cd, pwd, ls, cat, more, and du.\n" +
		"File commands offer version selection. Use --latest to skip the prompt.\n" +
		"Directory listings show the newest versions. Use versions FILE for all versions.\n" +
		"Use restore PATH to copy a file or directory to a host directory.\n" +
		"Use ln to give a saved file version another path without copying data.\n" +
		"Use rm to remove live versions or tombstone add PATH to delete all versions\n" +
		"from the live archive and all snapshots and block future imports.\n" +
		"Paths and symbolic links resolve inside the archive. Type help for commands.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		sb, err := fs.GetSuperblock(&options)
		if err != nil {
			return err
		}
		shell := newArchiveShell(sb, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		shell.in = bufio.NewReader(commandInput(cmd))
		return shell.run()
	},
}

type archiveShell struct {
	sb          *fs.Superblock
	nodes       *archiveIndex
	cwd         string
	previous    string
	in          *bufio.Reader
	out, errOut io.Writer
	terminal    *os.File
	editor      *term.Terminal
	history     *commandHistory
	paging      bool
	pageLines   int
}

func newArchiveShell(sb *fs.Superblock, in io.Reader, out, errOut io.Writer) *archiveShell {
	s := &archiveShell{
		sb: sb, nodes: archiveTree(sb), cwd: "/", in: bufio.NewReader(in),
		out: out, errOut: errOut, pageLines: 23,
	}
	if input, ok := in.(*os.File); ok && term.IsTerminal(int(input.Fd())) {
		if output, ok := out.(*os.File); ok && term.IsTerminal(int(output.Fd())) {
			s.terminal, s.paging = input, true
			if _, height, err := term.GetSize(int(output.Fd())); err == nil && height > 1 {
				s.pageLines = height - 1
			}
		}
	}
	return s
}

var errShellExit = errors.New("exit shell")
var errShellHelp = errors.New("help displayed")

func (s *archiveShell) run() error {
	if s.terminal != nil {
		if s.history == nil {
			s.loadHistory(defaultHistoryPath)
		}
		defer s.saveHistory()
	}
	for {
		line, readErr := s.readCommand()
		// History is recorded by the editor, but saved after raw mode has been
		// restored, so any filesystem warning can be printed normally.
		s.saveHistory()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if len(line) > 0 {
			if err := s.execute(line); errors.Is(err, errShellExit) {
				return nil
			} else if err != nil && !errors.Is(err, errShellHelp) {
				fmt.Fprintln(s.errOut, err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			fmt.Fprintln(s.out)
			return nil
		}
	}
}

const shellHelp = `Commands (use COMMAND --help for flags):
  cd [-L|-P] [DIR|-]      Change directory; no argument returns to /
  pwd [-L|-P]             Print the current directory
  ls [-alhARdFtrS1] [--latest] [PATH...]  List files and directories
  versions [-hr] FILE     List all saved versions, newest first
  file [--json] PATH      Inspect media metadata in the latest version's first block
  cat [-nbsET] [--latest] FILE...  Print file contents
  more [-s] [-n LINES] [+LINE] [--latest] FILE...  Page through file contents
  du [-ahskbmc] [-d DEPTH] [--latest] [PATH...]  Show uncompressed sizes
  restore [--latest] PATH  Restore a file or directory to a host directory
  ln [-v ID|N] SOURCE DESTINATION  Link a regular-file version (default latest)
  ln [-v ID|N] --batch FILE       Link all pairs from a local JSON file atomically
  rm [-rRfiv] [--all-versions] PATH...  Remove saved versions (requires write access)
  tombstone [add] [-y] [--dry-run] PATH...  Delete all versions, including in snapshots, and block imports
  tombstone list          List blocked paths from the archive root
  help [COMMAND]         Show help
  exit, quit             Leave the shell (EOF also exits)

Tab completes commands and archive paths, extending a shared prefix or listing
matches. Up/Down recall the last 100 commands across sessions and restore the
unfinished line when returning past the newest command. Interactive history is
saved in ~/.erwtensoep_history; piped commands are not recorded.

Paths are archive-relative; / is the archive root. Quotes, backslash escapes,
and unquoted *, ?, [...] globs are supported. Pipes, redirects, variables,
and host commands are not interpreted. Directory browsing shows newest versions.
cat, more, du, restore and ls with file operands offer a numbered version choice when
several versions are saved. Choose one number, Enter to skip, or q to cancel;
--latest skips the chooser. Choices apply only to that command. du also asks
for files within directories. restore asks for a host directory after the
version choices. It skips existing paths. Press Enter at a blank prompt to cancel.
versions FILE lists every saved version of that path, including symlinks.
ls appends (N versions) to files and symlinks with multiple saved versions.
If a file and directory share a name, a selects the file and a/ selects the
directory. cd a enters the directory. ls and Tab show both a and a/.
ln shares file data between independent paths. Give a new destination name.
Use --version with a full ID from versions FILE or a number (1 = latest).
In a batch, source and destination are literal paths from the archive root.
rm a removes file versions; rm -r a/ removes descendants, leaving a intact.
Directories are inferred; empty directories and directory metadata are absent.
du counts logical file bytes, including hidden files, without deduplicating.
more uses Space for a page, Enter for a line, and q to stop; redirected output
is printed without paging. rm lists numbered versions when several are saved;
enter numbers/ranges, all, Enter to skip, or q to cancel the command.
--all-versions skips version selection; -i also confirms single-version/all-version
removals. -r/-R includes directory contents; -f skips missing paths, removes all
versions without prompts. -v lists removals. Tombstones cover the exact name
and all descendants, even when a file and directory share a name. Preview
with --dry-run. Use -y to skip confirmation. Shared file data is retained
while another entry needs it.
Read-only repositories, including tar repositories, block write commands before
argument expansion or confirmation. Help for these commands remains available.
`

// Register repository access requirements alongside each command's handler.
// Navigation changes shell state only and does not require repository writes.
type shellCommand struct {
	run           func(*archiveShell, []string) error
	requiresWrite bool
}

var shellCommandHandlers = map[string]shellCommand{
	"cd":        {run: (*archiveShell).cd},
	"pwd":       {run: (*archiveShell).pwd},
	"ls":        {run: (*archiveShell).ls},
	"versions":  {run: (*archiveShell).versions},
	"file":      {run: (*archiveShell).file},
	"cat":       {run: (*archiveShell).cat},
	"more":      {run: (*archiveShell).more},
	"du":        {run: (*archiveShell).du},
	"restore":   {run: (*archiveShell).restore},
	"ln":        {run: (*archiveShell).ln, requiresWrite: true},
	"rm":        {run: (*archiveShell).rm, requiresWrite: true},
	"tombstone": {run: (*archiveShell).tombstone, requiresWrite: true},
}

// A help request may reach a write command's flag parser, which returns before
// its handler performs work. Respect -- and the last explicit boolean value;
// a file operand named --help must not bypass the access check.
func shellHelpRequested(words []shellWord) bool {
	help := false
	for _, word := range words {
		switch word.text {
		case "--":
			return help
		case "--help", "--help=true":
			help = true
		case "--help=false":
			help = false
		}
	}
	return help
}

func (s *archiveShell) execute(line string) error {
	words, err := splitShellWords(line)
	if err != nil || len(words) == 0 {
		return err
	}
	name := words[0].text
	// Recognize the read-only form before dispatching the placement command.
	// An expanded file name must never become a subcommand.
	if name == "tombstone" && len(words) == 2 && (words[1].text == "list" || words[1].text == "ls") {
		return printTombstones(s.out, s.sb.Tombstones())
	}
	command, known := shellCommandHandlers[name]
	if known && command.requiresWrite && s.sb.ReadOnly() && !shellHelpRequested(words[1:]) {
		return fmt.Errorf("%s: requires write access: %w", name, storage.ErrReadOnly)
	}
	var args []string
	for i, word := range words[1:] {
		// A batch filename belongs to the host. Never expand it against
		// archive names, even when it contains literal glob characters.
		if name == "ln" && (words[i].text == "--batch" || strings.HasPrefix(word.text, "--batch=")) {
			args = append(args, word.text)
			continue
		}
		expanded := s.expand(word)
		if word.glob && (name == "tombstone" || name == "ln" || name == "restore") {
			// A matched path must never supply a flag such as -y or -v2,
			// or become a tombstone subcommand.
			for i, match := range expanded {
				if strings.HasPrefix(match, "-") || (name == "tombstone" && !strings.Contains(match, "/")) {
					expanded[i] = "./" + match
				}
			}
		}
		args = append(args, expanded...)
	}
	switch name {
	case "exit", "quit":
		if len(args) > 0 {
			return fmt.Errorf("%s: no arguments expected", name)
		}
		return errShellExit
	case "help":
		if len(args) == 0 {
			_, err = fmt.Fprint(s.out, shellHelp)
		} else if len(args) == 1 && args[0] != "help" {
			// A quoted help operand is a command name, never a command line.
			handler, ok := shellCommandHandlers[args[0]]
			if !ok {
				return fmt.Errorf("help: unknown command %q", args[0])
			}
			err = handler.run(s, []string{"--help"})
		} else {
			err = fmt.Errorf("usage: help [COMMAND]")
		}
	default:
		if known {
			err = command.run(s, args)
		} else {
			err = fmt.Errorf("unknown command; type help for available commands")
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (s *archiveShell) parseFlags(flags *pflag.FlagSet, args []string, usage string) error {
	flags.SetOutput(io.Discard)
	help := flags.Bool("help", false, "Show help")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *help {
		fmt.Fprintln(s.out, "Usage:", usage)
		flags.SetOutput(s.out)
		flags.PrintDefaults()
		return errShellHelp
	}
	return nil
}

type shellWord struct {
	text, pattern string
	glob          bool
	start, end    int // byte offsets in the input, including quotes and escapes
}

// Preserve quoting in the glob pattern so "*.txt" refers to a literal filename.
func splitShellWords(line string) ([]shellWord, error) {
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	return parseShellWords(line, false)
}

// Completion also parses partial words, including unfinished quotes/escapes.
func parseShellWords(line string, partial bool) ([]shellWord, error) {
	var words []shellWord
	var word shellWord
	var quote rune
	started, escaped := false, false
	appendRune := func(r rune, literal bool) {
		word.text += string(r)
		if literal && strings.ContainsRune(`*?[]\`, r) {
			word.pattern += `\`
		}
		word.pattern += string(r)
		if !literal && strings.ContainsRune("*?[", r) {
			word.glob = true
		}
	}
	for offset, r := range line {
		if !started && !unicode.IsSpace(r) {
			word.start = offset
		}
		switch {
		case escaped:
			// In double quotes, backslash is literal except before shell escapes.
			if quote == '"' && !strings.ContainsRune("\\\"$`", r) {
				appendRune('\\', true)
			}
			appendRune(r, true)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped, started = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				appendRune(r, true)
			}
		case r == '\'' || r == '"':
			quote, started = r, true
		case unicode.IsSpace(r):
			if started {
				word.end = offset
				words = append(words, word)
				word, started = shellWord{}, false
			}
		default:
			started = true
			appendRune(r, false)
		}
	}
	if !partial && (escaped || quote != 0) {
		return nil, fmt.Errorf("unfinished quote or escape")
	}
	if started {
		word.end = len(line)
		words = append(words, word)
	}
	return words, nil
}

func (s *archiveShell) expand(word shellWord) []string {
	if !word.glob {
		return []string{word.text}
	}
	candidates := []string{"."}
	if path.IsAbs(word.pattern) {
		candidates[0] = "/"
	}
	join := func(prefix, component string) string {
		if prefix == "." {
			return component
		}
		return strings.TrimSuffix(prefix, "/") + "/" + component
	}
	for _, part := range strings.Split(word.pattern, "/") {
		if part == "" {
			continue
		}
		var next []string
		seen := make(map[string]bool)
		add := func(name string) {
			if !seen[name] {
				next = append(next, name)
				seen[name] = true
			}
		}
		for _, candidate := range candidates {
			n, err := s.resolveDirectory(candidate)
			if err != nil || !n.isDir() {
				continue
			}
			if part == "." || part == ".." {
				add(join(candidate, part))
				continue
			}
			for _, child := range n.children() {
				base := path.Base(child.path)
				if strings.HasPrefix(base, ".") && !strings.HasPrefix(part, ".") {
					continue
				}
				if match, _ := path.Match(part, base); match {
					// Keep .. in the result: cleaning it here would change paths
					// that traverse symbolic links before expanding the next part.
					name := join(candidate, base)
					if child.isDir() && !s.nodes.lookup(child.path).isDir() {
						name = directoryKey(name)
					}
					add(name)
				}
			}
		}
		candidates = next
	}
	if strings.HasSuffix(word.pattern, "/") {
		var directories []string
		seen := make(map[string]bool)
		for _, candidate := range candidates {
			name := directoryKey(candidate)
			if n, err := s.resolveDirectory(candidate); err == nil && n.isDir() && !seen[name] {
				directories = append(directories, name)
				seen[name] = true
			}
		}
		candidates = directories
	}
	if len(candidates) == 0 {
		return []string{word.text}
	}
	return candidates
}
