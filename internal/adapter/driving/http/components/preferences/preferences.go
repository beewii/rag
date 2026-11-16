package preferences

// Option is one choice of a switch. Short is the visible text of a language
// option, its tag; Label names the option for assistive technology.
type Option struct {
	Value   string
	Label   string
	Short   string
	Current bool
}

// Switch is one preference form: Action receives the chosen Name, then
// sends the browser back to ReturnTo.
type Switch struct {
	ID       string
	Action   string
	Name     string
	ReturnTo string
	Label    string
	Options  []Option
}

func pressed(current bool) string {
	if current {
		return "true"
	}
	return "false"
}
