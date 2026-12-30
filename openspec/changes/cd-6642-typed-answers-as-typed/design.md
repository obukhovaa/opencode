## Decisions

### The rule keys on channel and source
The `external` client is the only one known to stamp every click, and `source: message` is an explicit statement that the text was typed. Input without a source keeps today's handling, because an older caller may send a click that way. Other channels keep the shared parsing.

### Whether the list was shown is recorded per peer
Rendering falls back to the numbered list per peer, so the pending question records which peers were sent it, before the send, because a reply can arrive first. A message written before the question was shown never counts as having seen the list.

### With the list shown, only numbers are translated
A reply made up of valid option numbers selects those options, with a label still winning over a position. Anything else, such as "1, but not blue", stays whole.

### Typed answers are not remembered
The cache exists for repeated clicks. Remembering a typed answer would drop a first click with the same words, so such a click now reaches the agent as a message.

### A question that does not allow custom answers
Typed text used to be dropped there and the agent saw no answer. It now gets the text and can ask again, as already happens for an answer with a file.
