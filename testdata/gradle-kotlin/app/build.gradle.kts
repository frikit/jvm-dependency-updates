plugins {
    alias(libs.plugins.kotlin.jvm)
}

dependencies {
    implementation(project(":lib"))
    implementation(platform(libs.jackson.bom))
    testImplementation(libs.junit)
}
