<?php
/**
 * Jabali Cache — requests with a query string are served, never stored.
 *
 *   php tests/test-page-cache-query.php
 *
 * Each scenario runs in a child PHP process (a cache hit exits) against an
 * in-memory stand-in for the Redis client. Exits non-zero on any failure.
 *
 * @package Jabali_Cache
 */

if ( 'cli' !== PHP_SAPI ) {
	exit;
}

error_reporting( E_ALL );

// Child mode: php test-page-cache-query.php <scenario>.
if ( isset( $argv[1] ) ) {
	define( 'ABSPATH', __DIR__ . '/' );

	class Jabali_Cache_Config {
		public static function load() {
			return array(
				'enabled'         => true,
				'page_cache'      => true,
				'prefix'          => 'tst:',
				'page_ttl'        => 300,
				'page_exclusions' => array(),
			);
		}
	}

	class Jabali_Cache_Client {
		public static $stored = array();
		public static $locks  = 0;
		public static $seed   = null;
		public function __construct( $cfg ) {}
		public function connect() {
			return true;
		}
		public function mget( array $keys ) {
			$out = array();
			foreach ( $keys as $k ) {
				if ( false !== strpos( $k, ':gen:' ) ) {
					$out[ $k ] = '1';
				} else {
					$out[ $k ] = self::$seed ? serialize( self::$seed ) : false;
				}
			}
			return $out;
		}
		public function get( $key ) {
			return self::$seed ? serialize( self::$seed ) : false;
		}
		public function generation( $key ) {
			return '1';
		}
		public function add( $key, $value, $ttl = 0 ) {
			self::$locks++;
			return true;
		}
		public function set( $key, $value, $ttl = 0, $keepttl = false ) {
			self::$stored[] = $key;
			return true;
		}
		public function del( $keys ) {
			return 1;
		}
	}

	require __DIR__ . '/../includes/class-page-cache.php';

	list( , $scenario ) = $argv;
	list( $uri, $seed ) = explode( '|', $scenario . '|' );
	$_SERVER['REQUEST_METHOD'] = 'GET';
	$_SERVER['REQUEST_URI']    = $uri;
	$_SERVER['HTTP_HOST']      = 'example.test';
	$base                      = array( 'body' => 'CACHED', 'type' => 'text/html', 'created' => time(), 'pgen' => '1' );
	if ( 'fresh' === $seed ) {
		Jabali_Cache_Client::$seed = $base + array( 'expires_at' => time() + 100 );
	} elseif ( 'stale' === $seed ) {
		Jabali_Cache_Client::$seed = $base + array( 'expires_at' => time() - 5 );
	}
	register_shutdown_function(
		function () {
			echo "\nSTATE stored=" . count( Jabali_Cache_Client::$stored ) . ' locks=' . Jabali_Cache_Client::$locks . "\n";
		}
	);
	( new Jabali_Cache_Page_Cache() )->run();
	// Not served from cache: render a page through the output buffer, as WP would.
	echo 'RENDERED';
	while ( ob_get_level() > 0 ) {
		ob_end_flush();
	}
	exit;
}

$tests  = 0;
$failed = 0;

function jc_assert( $cond, $msg ) {
	global $tests, $failed;
	$tests++;
	if ( $cond ) {
		echo "  ok   - {$msg}\n";
	} else {
		$failed++;
		echo "  FAIL - {$msg}\n";
	}
}

function jc_run( $scenario ) {
	return (string) shell_exec( escapeshellarg( PHP_BINARY ) . ' ' . escapeshellarg( __FILE__ ) . ' ' . escapeshellarg( $scenario ) . ' 2>&1' );
}

echo "Query string requests are served but not stored:\n";
$o = jc_run( '/p/?utm_source=x|' );
jc_assert( false !== strpos( $o, 'RENDERED' ) && false !== strpos( $o, 'stored=0 locks=0' ), 'query MISS renders, stores nothing, takes no lock' );
$o = jc_run( '/p/?utm_source=x|fresh' );
jc_assert( 0 === strpos( $o, 'CACHED' ) && false !== strpos( $o, 'stored=0 locks=0' ), 'query request with a fresh page is served' );
$o = jc_run( '/p/?utm_source=x|stale' );
jc_assert( 0 === strpos( $o, 'CACHED' ) && false !== strpos( $o, 'stored=0 locks=0' ), 'query request with a stale page is served and takes no lock' );
$o = jc_run( '/p/|' );
jc_assert( false !== strpos( $o, 'RENDERED' ) && false !== strpos( $o, 'stored=1 locks=1' ), 'empty-query MISS still stores' );
$o = jc_run( '/p/?|' );
jc_assert( false !== strpos( $o, 'stored=1 locks=1' ), 'bare "?" counts as an empty query and stores' );
$o = jc_run( '/p/|stale' );
jc_assert( 0 !== strpos( $o, 'CACHED' ) && false !== strpos( $o, 'stored=1 locks=1' ), 'empty-query stale copy is regenerated under the lock' );

echo "\n{$tests} tests, {$failed} failed\n";
exit( $failed ? 1 : 0 );
