plugins {
    // 로컬 JDK 가 25 가 아니어도 빌드되게 툴체인을 자동으로 받아 온다.
    id("org.gradle.toolchains.foojay-resolver-convention") version "1.0.0"
}

rootProject.name = "objstore-api"
