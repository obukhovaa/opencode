## Design

**Filter by capability, not by channel name.** The fan-out skips tool-card renders for a peer whose adapter implements `ProgressRelayer` and not `MessageEditor`. This is the test `deliverProgress` already uses.

**Runs without a card.** The run still counts its tool calls, in a tracker that posts no card and stays silent until a call fails. From then on relay peers get its states, terminal state included. A lone `running` frame was rejected: a consumer would keep showing a turn in progress that no later frame closes. For the same reason a failure handled after the terminal state is only logged.

**Fixed reason text.** The external adapter replaces the reason, so in-process chat cards keep the real one. A non-empty text keeps "a call failed" readable for a consumer that tests the key.

**Rejected frame.** Counters are cumulative, so the next state carries the failure. A lost terminal state is not replaced, as before.

**Run errors.** The failure reply stays, without its reason, because a run can fail with no `progress` frame. The fan-out sends one message to all peers, so `Outbound` carries the relay's version next to `Text`, and the fan-out picks it by the same capability test.
