// The app that macOS starts for an aven:// link. It passes each link to
// the script that HANDLER names, and it exits after every script ends.

#import <AppKit/AppKit.h>

@interface AppDelegate : NSObject <NSApplicationDelegate>
@end

@implementation AppDelegate {
  NSUInteger _running;
}

- (void)quitWhenIdle {
  if (_running == 0) {
    [NSApp terminate:nil];
  }
}

// An app that someone starts without a link gets no event to act on.
- (void)applicationDidFinishLaunching:(NSNotification *)notification {
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC),
                 dispatch_get_main_queue(), ^{
                   [self quitWhenIdle];
                 });
}

// The link is one argument of the script, so no shell parses it.
- (void)application:(NSApplication *)application
           openURLs:(NSArray<NSURL *> *)urls {
  for (NSURL *url in urls) {
    NSTask *task = [[NSTask alloc] init];
    task.executableURL = [NSURL fileURLWithPath:@HANDLER];
    task.arguments = @[ url.absoluteString ];
    task.standardInput = NSFileHandle.fileHandleWithNullDevice;
    task.terminationHandler = ^(NSTask *ended) {
      dispatch_async(dispatch_get_main_queue(), ^{
        self->_running--;
        [self quitWhenIdle];
      });
    };
    NSError *error = nil;
    if ([task launchAndReturnError:&error]) {
      _running++;
    } else {
      NSLog(@"cannot start %s: %@", HANDLER, error);
    }
  }
}

@end

int main(void) {
  @autoreleasepool {
    AppDelegate *delegate = [[AppDelegate alloc] init];
    NSApplication *application = NSApplication.sharedApplication;
    application.delegate = delegate;
    [application run];
  }
  return 0;
}
