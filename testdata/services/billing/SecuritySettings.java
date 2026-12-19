package com.acme.billing;

import java.util.Properties;

public final class SecuritySettings {
    private SecuritySettings() {}

    public static boolean isTlsEnabled(Properties props) {
        return Boolean.parseBoolean(props.getProperty("security.tls.enabled", "true"));
    }
}
