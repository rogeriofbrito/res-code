package experiments;

import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;
import java.util.regex.Pattern;

import net.minidev.json.JSONValue;
import org.yaml.snakeyaml.LoaderOptions;
import org.yaml.snakeyaml.Yaml;
import org.yaml.snakeyaml.constructor.SafeConstructor;

public final class LitmusExperiment {

    private static final String LIST_EXPERIMENT_QUERY =
            "query listExperiment($projectID: ID!, $request: ListExperimentRequest!) {" +
                    " listExperiment(projectID: $projectID, request: $request) {" +
                    " experiments { experimentID name experimentManifest }" +
                    " }" +
                    "}";

    private static final String DELETE_EXPERIMENT_MUTATION =
            "mutation deleteChaosExperiment($projectID: ID!, $experimentID: String!) {" +
                    " deleteChaosExperiment(projectID: $projectID, experimentID: $experimentID)" +
                    "}";

    private static final long DELETE_POLL_MILLIS = 500;
    private static final int DELETE_TIMEOUT_SECONDS = 15;
    private static final int NAME_LIST_LIMIT = 100;

    private LitmusExperiment() {
    }

    public static Map<String, Object> findById(String experimentId) throws Exception {
        Map<String, Object> experiment = listedById(experimentId);
        if (experiment == null) {
            throw new AssertionError("Litmus experiment " + experimentId + " not found");
        }
        return toResult(experiment);
    }

    public static boolean existsById(String experimentId) throws Exception {
        return listedById(experimentId) != null;
    }

    public static Map<String, Object> findByName(String name) throws Exception {
        List<Map<String, Object>> matches = listedByExactName(name);
        if (matches.isEmpty()) {
            throw new AssertionError("Litmus experiment named " + name + " not found");
        }
        if (matches.size() > 1) {
            throw new AssertionError(
                    "expected one Litmus experiment named " + name + ", found " + matches.size());
        }
        return toResult(matches.get(0));
    }

    public static boolean existsByName(String name) throws Exception {
        return !listedByExactName(name).isEmpty();
    }

    public static void delete(String experimentId) throws Exception {
        Map<String, Object> variables = new LinkedHashMap<>();
        variables.put("projectID", requireEnv("LITMUS_PROJECT_ID"));
        variables.put("experimentID", experimentId);

        Map<String, Object> data = graphql("deleteChaosExperiment", DELETE_EXPERIMENT_MUTATION, variables);
        if (!Boolean.TRUE.equals(data.get("deleteChaosExperiment"))) {
            throw new AssertionError("Litmus deleteChaosExperiment did not return true for " + experimentId);
        }

        long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(DELETE_TIMEOUT_SECONDS);
        while (existsById(experimentId)) {
            if (System.nanoTime() >= deadline) {
                throw new AssertionError("Litmus experiment " + experimentId + " still listed after delete");
            }
            Thread.sleep(DELETE_POLL_MILLIS);
        }
    }

    private static Map<String, Object> listedById(String experimentId) throws Exception {
        Map<String, Object> request = new LinkedHashMap<>();
        request.put("experimentIDs", List.of(experimentId));
        for (Map<String, Object> experiment : experiments(list(request))) {
            if (experimentId.equals(experiment.get("experimentID"))) {
                return experiment;
            }
        }
        return null;
    }

    private static List<Map<String, Object>> listedByExactName(String name) throws Exception {
        // listExperiment treats experimentName as a regex and defaults to 15 rows.
        Map<String, Object> request = new LinkedHashMap<>();
        request.put("filter", Map.of("experimentName", "^" + Pattern.quote(name) + "$"));
        request.put("pagination", Map.of("page", 0, "limit", NAME_LIST_LIMIT));

        List<Map<String, Object>> matches = new ArrayList<>();
        for (Map<String, Object> experiment : experiments(list(request))) {
            if (name.equals(experiment.get("name"))) {
                matches.add(experiment);
            }
        }
        return matches;
    }

    private static Map<String, Object> list(Map<String, Object> request) throws Exception {
        Map<String, Object> variables = new LinkedHashMap<>();
        variables.put("projectID", requireEnv("LITMUS_PROJECT_ID"));
        variables.put("request", request);
        return graphql("listExperiment", LIST_EXPERIMENT_QUERY, variables);
    }

    private static List<Map<String, Object>> experiments(Map<String, Object> data) {
        Map<String, Object> listExperiment = asMap(data.get("listExperiment"), "Litmus listExperiment");
        Object value = listExperiment.get("experiments");
        if (value == null) {
            return List.of();
        }
        List<Map<String, Object>> experiments = new ArrayList<>();
        for (Object item : asList(value, "Litmus experiments")) {
            if (item instanceof Map) {
                experiments.add(asMap(item, "Litmus experiment"));
            }
        }
        return experiments;
    }

    private static Map<String, Object> graphql(
            String operationName, String query, Map<String, Object> variables) throws Exception {
        String endpoint = requireEnv("LITMUS_ENDPOINT");
        String token = requireEnv("LITMUS_ACCESS_TOKEN");

        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("operationName", operationName);
        payload.put("variables", variables);
        payload.put("query", query);

        // Litmus rejects Java's cleartext HTTP/2 upgrade attempt with 400.
        HttpClient client = HttpClient.newBuilder()
                .version(HttpClient.Version.HTTP_1_1)
                .connectTimeout(Duration.ofSeconds(10))
                .build();
        HttpRequest request = HttpRequest.newBuilder(URI.create(endpoint))
                .timeout(Duration.ofSeconds(15))
                .header("Content-Type", "application/json")
                .header("Authorization", "Bearer " + token)
                .POST(HttpRequest.BodyPublishers.ofString(JSONValue.toJSONString(payload)))
                .build();
        HttpResponse<String> response = client.send(request, HttpResponse.BodyHandlers.ofString());

        if (response.statusCode() < 200 || response.statusCode() >= 300) {
            String body = response.body();
            if (body.length() > 500) {
                body = body.substring(0, 500);
            }
            throw new AssertionError("Litmus query returned HTTP " + response.statusCode() + ": " + body);
        }

        Map<String, Object> root = asMap(JSONValue.parseWithException(response.body()), "Litmus response");
        Object errors = root.get("errors");
        if (errors instanceof List && !((List<?>) errors).isEmpty()) {
            throw new AssertionError("Litmus GraphQL error: " + errors);
        }
        return asMap(root.get("data"), "Litmus response data");
    }

    private static Map<String, Object> toResult(Map<String, Object> experiment) throws Exception {
        Object manifestValue = experiment.get("experimentManifest");
        if (!(manifestValue instanceof String)) {
            throw new AssertionError("Litmus experiment manifest is not a string");
        }
        Map<String, Object> manifest = asMap(
                JSONValue.parseWithException((String) manifestValue), "Litmus experiment manifest");

        Map<String, Object> result = new LinkedHashMap<>();
        result.put("experiment_id", experiment.get("experimentID"));
        result.put("name", experiment.get("name"));
        result.put("chaos_engine", findChaosEngine(manifest));
        return result;
    }

    private static Map<String, Object> findChaosEngine(Map<String, Object> manifest) {
        Map<String, Object> spec = asMap(manifest.get("spec"), "manifest spec");
        List<?> templates = asList(spec.get("templates"), "manifest templates");
        for (Object template : templates) {
            if (!(template instanceof Map)) {
                continue;
            }
            Object inputs = ((Map<?, ?>) template).get("inputs");
            if (!(inputs instanceof Map)) {
                continue;
            }
            Object artifacts = ((Map<?, ?>) inputs).get("artifacts");
            if (!(artifacts instanceof List)) {
                continue;
            }
            for (Object artifact : (List<?>) artifacts) {
                if (!(artifact instanceof Map)) {
                    continue;
                }
                Object raw = ((Map<?, ?>) artifact).get("raw");
                if (!(raw instanceof Map)) {
                    continue;
                }
                Object data = ((Map<?, ?>) raw).get("data");
                if (!(data instanceof String)) {
                    continue;
                }
                Yaml yaml = new Yaml(new SafeConstructor(new LoaderOptions()));
                Object document = yaml.load((String) data);
                if (document instanceof Map) {
                    Map<String, Object> candidate = asMap(document, "ChaosEngine manifest");
                    if ("ChaosEngine".equals(candidate.get("kind"))) {
                        return candidate;
                    }
                }
            }
        }
        throw new AssertionError("ChaosEngine not found in Litmus experiment manifest");
    }

    private static String requireEnv(String name) {
        String value = System.getenv(name);
        if (value == null || value.isBlank()) {
            throw new IllegalStateException(name + " environment variable is required");
        }
        return value;
    }

    @SuppressWarnings("unchecked")
    private static Map<String, Object> asMap(Object value, String label) {
        if (!(value instanceof Map)) {
            throw new AssertionError(label + " is not an object");
        }
        return (Map<String, Object>) value;
    }

    private static List<?> asList(Object value, String label) {
        if (!(value instanceof List)) {
            throw new AssertionError(label + " is not an array");
        }
        return (List<?>) value;
    }

}
