plugins {
    `java-gradle-plugin`
    `maven-publish`
}

group = "io.github.frikit"
version = "0.1.0-SNAPSHOT"

java {
    sourceCompatibility = JavaVersion.VERSION_17
    targetCompatibility = JavaVersion.VERSION_17
}

repositories { mavenCentral() }

dependencies {
    testImplementation("org.junit.jupiter:junit-jupiter:5.11.4")
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

tasks.test { useJUnitPlatform() }

gradlePlugin {
    plugins {
        create("jvmup") {
            id = "io.github.frikit.jvmup"
            implementationClass = "io.github.frikit.jvmup.JvmupPlugin"
        }
    }
}
