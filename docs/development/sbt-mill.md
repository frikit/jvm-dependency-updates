# sbt and Mill plugins

## Stage 1: Adapter contracts
**Goal**: Exercise the commands with a shell executable.
**Success Criteria**: Check the working directory, arguments, output and exit handling.
**Tests**: sbt scripted and the Mill consumer script.
**Status**: Complete

## Stage 2: Local builds
**Goal**: Package the commands and document local installation.
**Success Criteria**: Resolve each plugin from a consumer build.
**Tests**: Cross-build sbt and publish the Mill 1.4.1 artifact locally.
**Status**: Complete

## Stage 3: Nested builds
**Goal**: Run the native checker from each plugin.
**Success Criteria**: Print dependency reports from copies of the matching fixtures.
**Tests**: Run the sbt 1, sbt 2 and Mill commands with a locally compiled binary.
**Status**: Complete
