package io.github.frikit.jvmup;

import org.gradle.api.provider.ListProperty;
import org.gradle.api.provider.Property;

public interface JvmupExtension {
    Property<String> getBinary();
    ListProperty<String> getArgs();
}
