// Package approval lets the owner allow once or deny a pending command of a desktop
// coding session from a Slack direct message.
//
// A provider's synchronous PermissionRequest hook runs `agentcy approval-hook`, which
// sends the live request to the local broker over a private Unix socket and waits. The
// broker records the request, posts a card with Allow once and Deny to the owner's
// Slack DM over Socket Mode, and returns the first authorized decision to that same
// waiting hook. The provider alone executes the command. When the hook connection
// closes first (the desktop dialog was answered, the turn was interrupted, the app
// closed), the request ends and a later click authorizes nothing.
package approval
