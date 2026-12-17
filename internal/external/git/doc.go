// Package git executes host git commands for the external module without
// prompting, with a fixed locale, and without changing the user's clones,
// except that FetchTarget advances the remote-tracking branch
// refs/remotes/origin/<target>.
package git
