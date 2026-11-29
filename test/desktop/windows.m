// Lists windows of processes whose name contains argv[1], one per line:
//   <id> <onscreen> <layer> <x>,<y>,<w>,<h> <owner> | <title>
// Used to screenshot the desktop app with `screencapture -l <id>`.
//   clang -framework Foundation -framework CoreGraphics windows.m -o windows
#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>

int main(int argc, char **argv) {
  @autoreleasepool {
    NSString *needle = argc > 1 ? [NSString stringWithUTF8String:argv[1]] : @"";
    NSArray *list = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionAll, kCGNullWindowID));
    for (NSDictionary *w in list) {
      NSString *owner = w[(id)kCGWindowOwnerName] ?: @"";
      if (needle.length && [owner rangeOfString:needle].location == NSNotFound) continue;
      NSDictionary *b = w[(id)kCGWindowBounds];
      printf("%d %d %d %d,%d,%d,%d %s | %s\n",
        [w[(id)kCGWindowNumber] intValue], [w[(id)kCGWindowIsOnscreen] boolValue], [w[(id)kCGWindowLayer] intValue],
        [b[@"X"] intValue], [b[@"Y"] intValue], [b[@"Width"] intValue], [b[@"Height"] intValue],
        owner.UTF8String, [(w[(id)kCGWindowName] ?: @"") UTF8String]);
    }
  }
  return 0;
}
