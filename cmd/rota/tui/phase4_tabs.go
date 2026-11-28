package tui

// The Sessions and Services tabs take their places, 2 and 4, beside
// Accounts and Ask (R25): one file registers both, so each tab's own file
// stays as its task wrote it.
func init() {
	register(tabsSessions, newSessions)
	register(tabsServices, newServices)
}
