## ADDED Requirements

### Requirement: Native bridge identities can disable built-in chat commands

A Slack, Mattermost or Telegram identity with `disableCommands: true` SHALL refuse every recognized bridge chat command available to that channel before executing its handler. The refusal SHALL consume the command. Ordinary messages and unrecognized slash-prefixed text SHALL retain their usual handling.

#### Scenario: Commands on a restricted Slack identity

- **GIVEN** a Slack identity with `disableCommands: true`
- **WHEN** a recognized bridge command or one of its aliases arrives on that identity
- **THEN** the bridge replies that commands are disabled for the app and leaves the session and runtime state unchanged.

#### Scenario: Another identity retains its controls

- **GIVEN** another Slack app on the same runtime omits the option
- **WHEN** its user requests help
- **THEN** the existing help handler runs.
