//go:build darwin && cgo

// LocalAuthentication bridge. Manual reference counting (cgo compiles
// Objective-C without ARC by default).

#import <Foundation/Foundation.h>
#import <LocalAuthentication/LocalAuthentication.h>
#include <string.h>

static void copyErr(NSError *e, char *err, int errlen) {
	if (err == NULL || errlen <= 0) return;
	const char *s = e ? [[e localizedDescription] UTF8String] : "";
	strncpy(err, s ? s : "", errlen - 1);
	err[errlen - 1] = 0;
}

void *sg_la_new(void) {
	return [[LAContext alloc] init];
}

void sg_la_free(void *ctx) {
	[(LAContext *)ctx release];
}

int sg_la_can(void *ctx, char *err, int errlen) {
	NSError *e = nil;
	if ([(LAContext *)ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&e]) return 0;
	copyErr(e, err, errlen);
	return 3;
}

void sg_la_invalidate(void *ctx) {
	[(LAContext *)ctx invalidate];
}

int sg_la_evaluate(void *ctx, const char *reason, char *err, int errlen) {
	LAContext *la = (LAContext *)ctx;
	NSError *ce = nil;
	if (![la canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&ce]) {
		copyErr(ce, err, errlen);
		return 3;
	}
	__block int result = 1;
	__block NSError *failure = nil;
	dispatch_semaphore_t sem = dispatch_semaphore_create(0);
	NSString *r = [NSString stringWithUTF8String:reason];
	[la evaluatePolicy:LAPolicyDeviceOwnerAuthentication
	   localizedReason:r
	             reply:^(BOOL success, NSError *e) {
		if (success) {
			result = 0;
		} else {
			failure = [e retain];
			switch (e.code) {
			case LAErrorUserCancel:
			case LAErrorSystemCancel:
			case LAErrorAppCancel:
				result = 2;
				break;
			default:
				result = 1;
			}
		}
		dispatch_semaphore_signal(sem);
	}];
	dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
	dispatch_release(sem);
	if (failure) {
		copyErr(failure, err, errlen);
		[failure release];
	}
	return result;
}
