# Core implementation

## Stage 1: Version policy
**Goal**: Compare Maven versions and classify eligible updates.
**Success Criteria**: Maven ordering and project policy vectors pass.
**Tests**: Ordering, aliases, stability, flavours, dynamic selectors and classification.
**Status**: Complete

## Stage 2: Metadata
**Goal**: Fetch metadata from declared repositories with credentials and mirrors.
**Success Criteria**: Concurrent requests share results and distinguish absence from failure.
**Tests**: Local HTTP, file repositories, authentication, cache, concurrency and cancellation.
**Status**: Complete

## Stage 3: Check
**Goal**: Evaluate every included declaration with its module's repository and version policies.
**Success Criteria**: Results preserve declaration order and errors remain visible.
**Tests**: Repository routing, deduplication, filters, update classes and incomplete checks.
**Status**: Complete

## Stage 4: Report and verification
**Goal**: Render text, JSON and Markdown.
**Success Criteria**: Golden reports match and repository formatting, vet and tests pass.
**Tests**: Output fixtures, display options and write failures.
**Status**: Complete
