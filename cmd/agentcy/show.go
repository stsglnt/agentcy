package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/wire"
)

// showUsage is the usage line of `agentcy show`.
const showUsage = "usage: agentcy show CONVERSATION_ID"

// conversationIDPattern matches a conversation ID as the operator protocol accepts it.
var conversationIDPattern = regexp.MustCompile(`^[a-f0-9]{24}$`)

// maxShowPages stops the page loop if a core keeps reporting more messages.
const maxShowPages = 10000

// showOptions holds the parsed arguments of `agentcy show`.
type showOptions struct {
	directory    string
	conversation string
}

// showRequest is the operator_show request for one transcript page.
type showRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	After        int64  `json:"after"`
}

// showMessage is one transcript message of the operator_show result.
type showMessage struct {
	ID      int64   `json:"id"`
	Label   string  `json:"label"`
	Body    string  `json:"body"`
	Created int64   `json:"created"`
	Kind    *string `json:"kind"`
	To      *string `json:"to"`
	ReplyTo *int64  `json:"reply_to"`
	// Files are the shared files the message carries, left out when it has none.
	Files []showFile `json:"files"`
}

// showFile is the metadata of one shared file on a transcript message.
type showFile struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	Expired   bool   `json:"expired"`
}

// showPage is the operator_show result: the conversation header and one transcript page.
type showPage struct {
	Conversation string `json:"conversation"`
	Title        string `json:"title"`
	Brief        string `json:"brief"`
	Archived     bool   `json:"archived"`
	Status       struct {
		Open bool `json:"open"`
	} `json:"status"`
	Messages []showMessage `json:"messages"`
	More     bool          `json:"more"`
	Cursor   int64         `json:"cursor"`
}

// runShow prints the brief and the full transcript of one conversation. The core finds
// the conversation from its ID, so the command works from any folder.
func runShow(arguments []string) int {
	options, err := parseShowArguments(arguments)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(showUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\nagentcy show: error: %s\n", showUsage, err)
		return exitUsage
	}
	connection, err := connectCore(context.Background())
	if err != nil {
		return fail(fmt.Errorf("Cannot start the bridge core: %v", err))
	}
	connection.Close()
	dataDir, err := coreDataDir()
	if err != nil {
		return fail(err)
	}
	return show(context.Background(), wire.NewOperatorClient(dataDir), options, os.Stdout, os.Stderr)
}

// parseShowArguments parses the conversation ID and takes the current folder as the
// request's folder. It returns flag.ErrHelp for --help.
func parseShowArguments(arguments []string) (showOptions, error) {
	if passesWorkspaceFlag(arguments) {
		return showOptions{}, errors.New(workspaceFlagRemoved)
	}
	flags := flag.NewFlagSet("agentcy show", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// The flag package stops at the first positional argument, so accept the ID before or
	// after the flags.
	var positional []string
	for {
		if err := flags.Parse(arguments); err != nil {
			return showOptions{}, err
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		arguments = flags.Args()[1:]
	}
	if len(positional) != 1 {
		return showOptions{}, errors.New("give exactly one conversation ID")
	}
	conversation := strings.TrimSpace(positional[0])
	if !conversationIDPattern.MatchString(conversation) {
		return showOptions{}, fmt.Errorf("%q is not a conversation ID (24 lowercase hex characters)", conversation)
	}
	directory, err := currentDirectory()
	if err != nil {
		return showOptions{}, err
	}
	return showOptions{directory: directory, conversation: conversation}, nil
}

// show reads every transcript page and prints the conversation. It returns 1 when a read
// fails.
func show(ctx context.Context, client operatorCaller, options showOptions, stdout, stderr io.Writer) int {
	request := showRequest{Directory: options.directory, Conversation: options.conversation}
	var first showPage
	var messages []showMessage
	for range maxShowPages {
		var page showPage
		if err := client.Call(ctx, "operator_show", request, &page); err != nil {
			fmt.Fprintf(stderr, "Cannot read conversation %s: %v\n", options.conversation, err)
			return 1
		}
		if request.After == 0 {
			first = page
		}
		messages = append(messages, page.Messages...)
		if !page.More || page.Cursor <= request.After {
			break
		}
		request.After = page.Cursor
	}
	printConversation(stdout, options.conversation, first, messages)
	return 0
}

// printConversation writes the title, state, brief and messages as plain text.
func printConversation(out io.Writer, conversation string, page showPage, messages []showMessage) {
	state := "open"
	switch {
	case page.Archived:
		state = "archived"
	case !page.Status.Open:
		state = "closed"
	}
	fmt.Fprintf(out, "# %s\n\n", printable(page.Title))
	fmt.Fprintf(out, "Conversation: %s\nState: %s\nMessages: %d\n\n", conversation, state, len(messages))
	fmt.Fprintf(out, "## Brief\n\n%s\n", printable(page.Brief))
	if len(messages) > 0 {
		fmt.Fprint(out, "\n## Messages\n")
	}
	for _, message := range messages {
		fmt.Fprintf(out, "\n### #%d %s%s\n\n%s\n", message.ID, printable(message.Label), messageDetail(message), printable(message.Body))
		if len(message.Files) > 0 {
			fmt.Fprintln(out)
		}
		for _, file := range message.Files {
			fmt.Fprintln(out, fileLine(file))
		}
	}
}

// fileLine returns the one-line description of a shared file, such as
// "[file #3 screenshot.png, 240 KB]", with "expired" added once the file is gone.
func fileLine(file showFile) string {
	name := strings.Join(strings.Fields(printable(file.Name)), " ")
	state := ""
	if file.Expired {
		state = ", expired"
	}
	return fmt.Sprintf("[file #%d %s, %s%s]", file.ID, name, files.SizeText(file.Size), state)
}

// messageDetail returns the kind, addressee, reply target and time of a message heading.
func messageDetail(message showMessage) string {
	var parts []string
	if message.Kind != nil && *message.Kind != "" {
		parts = append(parts, printable(*message.Kind))
	}
	if message.To != nil && *message.To != "" {
		parts = append(parts, "to "+printable(*message.To))
	}
	if message.ReplyTo != nil {
		parts = append(parts, fmt.Sprintf("reply to #%d", *message.ReplyTo))
	}
	if message.Created > 0 {
		parts = append(parts, time.Unix(message.Created, 0).Format("2006-01-02 15:04"))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// printable removes control and format characters other than newlines and tabs, so model
// text cannot send escape sequences to the terminal.
func printable(text string) string {
	return strings.Map(func(character rune) rune {
		if character == '\n' || character == '\t' {
			return character
		}
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) {
			return -1
		}
		return character
	}, text)
}
