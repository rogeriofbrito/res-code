function fn() {
  var System = Java.type('java.lang.System');
  var baseUrl = karate.properties['baseUrl'] ||
      System.getenv('RES_CODE_BASE_URL') ||
      'http://localhost:8080';
  baseUrl = String(baseUrl).replace(/\/+$/, '');
  return {
    baseUrl: baseUrl
  };
}
