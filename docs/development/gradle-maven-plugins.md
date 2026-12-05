## Stage 1: Stub tests
**Goal**: Exercise the public Gradle task and Maven goal in sample builds.
**Success Criteria**: Tests check argument boundaries, working directory, output and exit handling.
**Tests**: Gradle TestKit and Maven Invoker with a shell executable.
**Status**: Complete

## Stage 2: Local plugins
**Goal**: Package the two adapters and document local installation and use.
**Success Criteria**: Both plugin builds pass with local installation enabled.
**Tests**: Run the Gradle check and Maven verify lifecycles.
**Status**: Complete

## Stage 3: Fixture verification
**Goal**: Run the locally installed plugins against copies of all three fixtures.
**Success Criteria**: Each nested build completes and prints a dependency report.
**Tests**: Run jvmupUpdates on the Groovy and Kotlin builds and updates on the Maven reactor.
**Status**: Complete
