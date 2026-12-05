package tray

// MenuItem is one entry of the tray menu.
type MenuItem struct {
	Key       string // stable across updates, so a click always reaches the item it was meant for
	Label     string
	Disabled  bool
	Separator bool
	Check     int // 0: plain item, 1: unchecked checkbox, 2: checked checkbox
	Children  []MenuItem
	OnClick   func()
}

// State is everything the tray shows.
type State struct {
	Badge   Badge
	Tooltip string // first line is the title, the rest the body
	Menu    []MenuItem
}
