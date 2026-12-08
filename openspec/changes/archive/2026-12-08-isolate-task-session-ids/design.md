## Decisions

Reserve a UUID on the completed assistant tool-call part before dispatch. Direct task callers without a reservation allocate one during creation. Allocate fresh children through the existing insert path and pass the resulting session handle through normal metadata, permission linking and cost accounting. Keep provider IDs on the wire and in completion correlations. A legacy saved call may use its old child ID when the child belongs to the displayed parent.
