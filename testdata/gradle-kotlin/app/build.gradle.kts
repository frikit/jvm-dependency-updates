plugins {
    alias(libs.plugins.kotlin.jvm)
}

dependencies {
    api(kotlin("stdlib", libs.versions.kotlin.get()))
    implementation(project(":lib"))
    implementation(platform(libs.jackson.bom))
    testImplementation(libs.junit)
}
