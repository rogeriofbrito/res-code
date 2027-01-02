package experiments;

import java.net.URI;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.concurrent.TimeUnit;

public final class ExperimentDatabase {

    private static final long STATUS_POLL_MILLIS = 1000;

    private ExperimentDatabase() {
    }

    public static Map<String, Object> findById(String id) throws Exception {
        ConnectionConfig config = ConnectionConfig.parse(resolveDatabaseUrl());
        try (Connection connection = config.connect();
             PreparedStatement statement = connection.prepareStatement(
                     "SELECT id::text AS id, name, status::text AS status, " +
                             "spec::text AS spec " +
                             "FROM experiments WHERE id = ?::uuid")) {
            statement.setString(1, id);
            try (ResultSet resultSet = statement.executeQuery()) {
                if (!resultSet.next()) {
                    throw new AssertionError(
                            "experiment not found in PostgreSQL for id " + id);
                }
                Map<String, Object> row = new LinkedHashMap<>();
                row.put("id", resultSet.getString("id"));
                row.put("name", resultSet.getString("name"));
                row.put("status", resultSet.getString("status"));
                row.put("spec", resultSet.getString("spec"));
                return row;
            }
        }
    }

    public static Map<String, Object> awaitStatus(
            String id, String expectedStatus, int timeoutSeconds) throws Exception {
        long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSeconds);
        Map<String, Object> row = findById(id);
        while (true) {
            String status = (String) row.get("status");
            if (expectedStatus.equals(status)) {
                return row;
            }
            if ("FAILED".equals(status)) {
                throw new AssertionError(
                        "experiment " + id + " has status FAILED, expected " + expectedStatus);
            }
            if (System.nanoTime() >= deadline) {
                throw new AssertionError(
                        "timed out waiting for experiment " + id +
                                " to reach status " + expectedStatus + "; last status was " + status);
            }
            Thread.sleep(STATUS_POLL_MILLIS);
            row = findById(id);
        }
    }

    public static int countByName(String name) throws Exception {
        ConnectionConfig config = ConnectionConfig.parse(resolveDatabaseUrl());
        try (Connection connection = config.connect();
             PreparedStatement statement = connection.prepareStatement(
                     "SELECT count(*) FROM experiments WHERE name = ?")) {
            statement.setString(1, name);
            try (ResultSet resultSet = statement.executeQuery()) {
                if (!resultSet.next()) {
                    throw new AssertionError("count by name returned no row for " + name);
                }
                return resultSet.getInt(1);
            }
        }
    }

    private static String resolveDatabaseUrl() {
        String value = System.getenv("DATABASE_URL");
        if (value == null || value.isBlank()) {
            throw new IllegalStateException("DATABASE_URL environment variable is required");
        }
        return value;
    }

    private record ConnectionConfig(String jdbcUrl, String user, String password) {

        static ConnectionConfig parse(String databaseUrl) {
            URI uri;
            if (databaseUrl.startsWith("jdbc:postgresql://")) {
                uri = URI.create(databaseUrl.substring("jdbc:".length()));
            } else if (databaseUrl.startsWith("postgres://") || databaseUrl.startsWith("postgresql://")) {
                uri = URI.create(databaseUrl);
            } else {
                throw new IllegalArgumentException(
                        "databaseUrl must be a postgres:// or jdbc:postgresql:// connection string");
            }

            if (uri.getHost() == null) {
                throw new IllegalArgumentException("databaseUrl must include a host");
            }

            StringBuilder jdbcUrl = new StringBuilder("jdbc:postgresql://").append(uri.getHost());
            if (uri.getPort() != -1) {
                jdbcUrl.append(':').append(uri.getPort());
            }
            if (uri.getRawPath() != null && !uri.getRawPath().isEmpty()) {
                jdbcUrl.append(uri.getRawPath());
            }
            if (uri.getRawQuery() != null) {
                jdbcUrl.append('?').append(uri.getRawQuery());
            }

            String user = null;
            String password = null;
            String userInfo = uri.getUserInfo();
            if (userInfo != null) {
                int separator = userInfo.indexOf(':');
                if (separator >= 0) {
                    user = userInfo.substring(0, separator);
                    password = userInfo.substring(separator + 1);
                } else {
                    user = userInfo;
                }
            }
            return new ConnectionConfig(jdbcUrl.toString(), user, password);
        }

        Connection connect() throws SQLException {
            if (user == null) {
                return DriverManager.getConnection(jdbcUrl);
            }
            return DriverManager.getConnection(jdbcUrl, user, password == null ? "" : password);
        }

    }

}
