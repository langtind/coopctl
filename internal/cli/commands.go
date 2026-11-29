package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/langtind/ctlkit"
	"github.com/langtind/ctlkit/keystore"
	"github.com/langtind/ctlkit/session"

	"github.com/langtind/coopctl/internal/coop"
)

const (
	defaultLimit = 50
	maxLimit     = 500
)

// pause is the wait between two receipts in export, to be polite to Coop.
var pause = 300 * time.Millisecond

var (
	yearFlag  = ctlkit.Flag{Name: "year", Kind: ctlkit.Int, Value: "year", Help: "the year, this year when not given"}
	monthFlag = ctlkit.Flag{Name: "month", Kind: ctlkit.Int, Value: "month", Help: "the month, 1 to 12, this month when not given"}
)

// commands is the command table, the single description of the command
// line. Add a command or a flag here and nowhere else.
func (a *App) commands() []ctlkit.Command {
	return []ctlkit.Command{
		{
			Name:    "login",
			Summary: "Log in with Coop's own login page and store the login",
			Long:    loginSteps,
			Flags: []ctlkit.Flag{
				{Name: "print-url", Kind: ctlkit.Bool, Help: "start a login and print the address to open, for a browser driven by an agent"},
				{Name: "callback-stdin", Kind: ctlkit.Bool, Help: "finish a login started with --print-url, with the address the browser ended on from stdin"},
				{Name: "callback", Kind: ctlkit.String, Value: "address", Help: "the address the browser ended on"},
				ctlkit.JSONFlag,
			},
			Run: a.login,
		},
		// A login is moved to a server, never copied: Coop ends a login
		// whose old refresh token is used again.
		session.MoveCommand(a.Session, Name),
		session.ReceiveCommand(a.Session, Name),
		{
			Name:    "logout",
			Summary: "Remove the stored login",
			Run:     a.logout,
		},
		{
			Name:    "status",
			Summary: "Show whether a login is stored and how long it lasts, without calling Coop",
			Flags:   []ctlkit.Flag{ctlkit.JSONFlag},
			Run:     a.status,
		},
		{
			Name:    "refresh",
			Summary: "Renew the stored login now",
			Flags:   []ctlkit.Flag{ctlkit.JSONFlag},
			Run:     a.refresh,
		},
		{
			Name:    "purchases",
			Summary: "List the purchases of a month, newest first",
			Long:    "Lists what was paid with Coopay or with the member card scanned, in every Coop store: time, store, total and discount. The id of each purchase is what receipt takes.",
			Flags:   []ctlkit.Flag{yearFlag, monthFlag, ctlkit.LimitFlag(defaultLimit, maxLimit), ctlkit.JSONFlag, ctlkit.FieldsFlag},
			Run:     a.purchases,
		},
		{
			Name:    "receipt",
			Summary: "Show one receipt with every line",
			Long:    "Coop writes the time of a purchase without the year, so give --year for a purchase from another year than this one.",
			Args:    []ctlkit.Arg{{Name: "purchase-id", Required: true, Help: "the id, as purchases prints it, such as A0:/coop-1-1-2"}},
			Flags:   []ctlkit.Flag{yearFlag, ctlkit.JSONFlag, ctlkit.FieldsFlag},
			Run:     a.receipt,
		},
		{
			Name:    "receipt-pdf",
			Summary: "Save the receipt as the PDF Coop makes of it",
			Args:    []ctlkit.Arg{{Name: "purchase-id", Required: true, Help: "the id, as purchases prints it, such as A0:/coop-1-1-2"}},
			Flags:   []ctlkit.Flag{ctlkit.OutputFlag, ctlkit.JSONFlag},
			Run:     a.receiptPDF,
		},
		{
			Name:    "export",
			Summary: "Print every receipt of a year, with its lines, as one JSON document",
			Long:    "Fetches the purchases of each month and then each receipt, one request at a time. A year is a few hundred requests and takes a few minutes. Give --month to export one month.",
			Flags:   []ctlkit.Flag{yearFlag, monthFlag},
			Run:     a.export,
		},
	}
}

const loginSteps = `Coop logs in with an email, a password and a code sent by SMS, on its own login page. The password never passes through ` + Name + `.

In a terminal: "` + Name + ` login" prints an address. Open it, log in, and paste the address of the page the browser ends on. That page says it cannot be found, which is expected: the code is in its address.

For an agent driving a browser: "` + Name + ` login --print-url --json" prints the address and keeps the rest of the login in the store. Open it with "playwright-cli open <url> --headed", let the user log in, read the address with "playwright-cli --raw eval location.href", and pipe it to "` + Name + ` login --callback-stdin".

The login is kept in the system keyring, or in an encrypted file on a server (see the README), and renews itself. "--profile <name>" keeps a second login apart, such as another person's account. Coop hands out a new refresh token at every renewal and ends the login when an old one is used again, so a login is never copied to another machine: "` + Name + ` login move" moves it.`

type loginURL struct {
	URL string `json:"url"`
}

func (a *App) login(ctx context.Context, c *ctlkit.Call) error {
	switch {
	case c.Bool("print-url") && (c.Bool("callback-stdin") || c.Given("callback")):
		return ctlkit.Usagef("--print-url starts a login, and takes no callback")
	case c.Bool("print-url"):
		address, pending, err := a.Client.StartLogin()
		if err != nil {
			return err
		}
		data, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		if err := a.Pending.Set(string(data)); err != nil {
			return fmt.Errorf("keep the started login: %w", err)
		}
		return c.Print(loginURL{URL: address}, func(w io.Writer) {
			fmt.Fprintf(w, "Open this address and log in:\n%s\n\nThen run \"%s login --callback-stdin\" with the address the browser ended on.\n", address, Name)
		})
	case c.Bool("callback-stdin"):
		pending, err := a.pending()
		if err != nil {
			return err
		}
		callback, err := c.ReadLine()
		if err != nil {
			return fmt.Errorf("read the address: %w", err)
		}
		return a.finish(ctx, c, pending, callback)
	}

	address, pending, err := a.Client.StartLogin()
	if err != nil {
		return err
	}
	c.Note("Open this address and log in:\n%s\n", address)
	callback, err := c.Ask("Address the browser ended on", "callback")
	if err != nil {
		return err
	}
	return a.finish(ctx, c, pending, callback)
}

func (a *App) pending() (coop.Pending, error) {
	var pending coop.Pending
	data, err := a.Pending.Get()
	if errors.Is(err, keystore.ErrNotFound) || data == "" {
		return pending, ctlkit.Usagef("no login has been started").WithHint(`run "%s login --print-url" first.`, Name)
	}
	if err != nil {
		return pending, err
	}
	return pending, json.Unmarshal([]byte(data), &pending)
}

func (a *App) finish(ctx context.Context, c *ctlkit.Call, pending coop.Pending, callback string) error {
	login, err := a.Client.FinishLogin(ctx, pending, callback)
	if err != nil {
		return err
	}
	if err := a.Pending.Delete(); err != nil && !errors.Is(err, keystore.ErrNotFound) {
		c.Note("could not remove the started login: %v", err)
	}
	if err := a.Session.Save(login); err != nil {
		return fmt.Errorf("store the login: %w", err)
	}
	if a.Getenv(envToken) != "" {
		c.Note("%s is set and takes precedence over the stored login.", envToken)
	}
	fmt.Fprintf(c.Stdout, "Logged in. The login is in %s, and renews itself.\n", keystore.Describe(Name))
	return nil
}

func (a *App) logout(ctx context.Context, c *ctlkit.Call) error {
	if err := a.Session.Clear(); err != nil {
		return fmt.Errorf("remove the login: %w", err)
	}
	if a.Getenv(envToken) != "" {
		c.Note("%s is still set and keeps working.", envToken)
	}
	fmt.Fprintln(c.Stdout, "Removed the stored login.")
	return nil
}

// loginStatus is what status and refresh print.
type loginStatus struct {
	LoggedIn bool `json:"loggedIn"`
	// Source is "keyring" or "file", where the login is stored, or
	// "environment" when the variable is set.
	Source string `json:"source,omitempty"`
	// Profile is the profile the login is kept under.
	Profile string `json:"profile"`
	// AccessExpires is when the access token runs out. It is renewed
	// before then with the refresh token.
	AccessExpires string `json:"accessExpires,omitempty"`
	Renewable     bool   `json:"renewable"`
}

func (a *App) loginStatus() (loginStatus, error) {
	if strings.TrimSpace(a.Getenv(envToken)) != "" {
		return loginStatus{LoggedIn: true, Source: "environment"}, nil
	}
	login, err := a.Session.Load()
	if errors.Is(err, session.ErrNotLoggedIn) {
		return loginStatus{}, nil
	}
	if err != nil {
		return loginStatus{}, err
	}
	status := loginStatus{Source: a.storeKind(), Renewable: login.RefreshToken != ""}
	if !login.AccessExpires.IsZero() {
		status.AccessExpires = login.AccessExpires.UTC().Format(time.RFC3339)
	}
	status.LoggedIn = status.Renewable || login.AccessExpires.IsZero() || a.Now().Before(login.AccessExpires)
	return status, nil
}

func (a *App) status(ctx context.Context, c *ctlkit.Call) error {
	status, err := a.loginStatus()
	if err != nil {
		return err
	}
	status.Profile = keystore.CurrentProfile(Name)
	return c.Print(status, func(w io.Writer) { a.renderStatus(w, status) })
}

func (a *App) refresh(ctx context.Context, c *ctlkit.Call) error {
	if strings.TrimSpace(a.Getenv(envToken)) != "" {
		return ctlkit.Usagef("%s is set, and a token from the environment cannot be renewed", envToken)
	}
	login, err := a.Session.Load()
	if err != nil {
		return loginError(err)
	}
	if _, err := a.Session.Refresh(ctx, login.AccessToken); err != nil {
		return loginError(err)
	}
	return a.status(ctx, c)
}

// yearMonth reads --year and --month, with this year and month for the ones
// not given.
func (a *App) yearMonth(c *ctlkit.Call) (int, int, error) {
	now := a.Now().In(a.Zone)
	year, month := now.Year(), int(now.Month())
	if c.Given("year") {
		year = c.Int("year")
	}
	if c.Given("month") {
		month = c.Int("month")
	}
	if year < 2000 || year > now.Year() {
		return 0, 0, ctlkit.Usagef("--year takes 2000 to %d, not %d", now.Year(), year)
	}
	if month < 1 || month > 12 {
		return 0, 0, ctlkit.Usagef("--month takes 1 to 12, not %d", month)
	}
	return year, month, nil
}

// purchaseList is what purchases prints. Truncated says that the month has
// more than --limit purchases.
type purchaseList struct {
	coop.Month
	Truncated bool `json:"truncated"`
}

func (a *App) purchases(ctx context.Context, c *ctlkit.Call) error {
	year, month, err := a.yearMonth(c)
	if err != nil {
		return err
	}
	limit := c.Int("limit")
	if limit < 1 || limit > maxLimit {
		return ctlkit.Usagef("--limit takes 1 to %d, not %d", maxLimit, limit)
	}
	if err := a.authorize(ctx); err != nil {
		return err
	}
	m, err := a.Client.Month(ctx, year, month, a.Zone)
	if err != nil {
		return err
	}
	list := purchaseList{Month: *m}
	if len(list.Purchases) > limit {
		list.Purchases, list.Truncated = list.Purchases[:limit], true
	}
	return c.Print(list, func(w io.Writer) { renderPurchases(w, list) })
}

func (a *App) receipt(ctx context.Context, c *ctlkit.Call) error {
	year, _, err := a.yearMonth(c)
	if err != nil {
		return err
	}
	if err := a.authorize(ctx); err != nil {
		return err
	}
	r, err := a.Client.Receipt(ctx, c.Arg(0), year, a.Zone)
	if err != nil {
		return withIDHint(err)
	}
	return c.Print(r, func(w io.Writer) { renderReceipt(w, r) })
}

func (a *App) receiptPDF(ctx context.Context, c *ctlkit.Call) error {
	if err := a.authorize(ctx); err != nil {
		return err
	}
	id := coop.ReceiptID(c.Arg(0))
	data, err := a.Client.ReceiptPDF(ctx, id)
	if err != nil {
		return withIDHint(err)
	}
	return c.Save(data, id+".pdf")
}

// exported is what export prints.
type exported struct {
	Year     int             `json:"year"`
	Months   []int           `json:"months"`
	Receipts []*coop.Receipt `json:"receipts"`
}

func (a *App) export(ctx context.Context, c *ctlkit.Call) error {
	year, month, err := a.yearMonth(c)
	if err != nil {
		return err
	}
	months := []int{month}
	if !c.Given("month") {
		last := 12
		if now := a.Now().In(a.Zone); year == now.Year() {
			last = int(now.Month())
		}
		months = months[:0]
		for m := 1; m <= last; m++ {
			months = append(months, m)
		}
	}
	if err := a.authorize(ctx); err != nil {
		return err
	}
	out := exported{Year: year, Months: months, Receipts: []*coop.Receipt{}}
	for _, m := range months {
		list, err := a.Client.Month(ctx, year, m, a.Zone)
		if err != nil {
			return fmt.Errorf("%d-%02d: %w", year, m, err)
		}
		c.Note("%d-%02d: %d purchases", year, m, len(list.Purchases))
		for _, p := range list.Purchases {
			time.Sleep(pause)
			r, err := a.Client.Receipt(ctx, p.ID, year, a.Zone)
			if err != nil {
				return fmt.Errorf("receipt %s: %w", p.ID, err)
			}
			out.Receipts = append(out.Receipts, r)
		}
	}
	return c.PrintJSON(out)
}

// withIDHint tells where the ids come from when Coop does not know one.
func withIDHint(err error) error {
	if ctlkit.KindOf(err) != ctlkit.KindNotFound {
		return err
	}
	return ctlkit.NotFoundf("%w", err).WithHint(`run "%s purchases" to see the ids.`, Name)
}

// money writes an amount the Norwegian way, with a comma.
func money(f float64) string {
	return strings.Replace(strconv.FormatFloat(f, 'f', 2, 64), ".", ",", 1)
}

// storeKind is where a stored login is: "keyring" or "file".
func (a *App) storeKind() string {
	if config, err := keystore.ConfigFrom(a.Getenv, Name); err == nil {
		return string(config.Kind)
	}
	return "keyring"
}
