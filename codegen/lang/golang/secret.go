package golang

// SecretApp is what a program's secrets are kept under in the OS keyring:
// output's name, or "sngl-app" for a program that gave none. The keyring call
// reaches it as store._app folded to a literal, so nothing opens a secret store
// at run time.
func SecretApp(name string) string {
	return SettingsApp(name)
}
