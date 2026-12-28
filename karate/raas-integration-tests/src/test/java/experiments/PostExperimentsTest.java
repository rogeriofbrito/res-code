package experiments;

import com.intuit.karate.Results;
import com.intuit.karate.Runner;
import org.junit.jupiter.api.Test;

import static org.junit.jupiter.api.Assertions.assertEquals;

class PostExperimentsTest {

    @Test
    void testPostExperiments() {
        Results results = Runner.path("classpath:experiments/post-experiments.feature")
                .parallel(1);
        assertEquals(0, results.getFailCount(), results.getErrorMessages());
    }

}
