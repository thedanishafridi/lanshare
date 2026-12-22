# Needs: sudo apt install g++ make libssl-dev
CXX ?= g++
CXXFLAGS ?= -O2 -g
override CXXFLAGS += -std=c++17 -Wall -Wextra -Wpedantic -MMD -MP
LDLIBS = -lcrypto -pthread

OBJECTS = $(patsubst src/%.cpp,build/%.o,$(wildcard src/*.cpp))

lanshare: $(OBJECTS)
	$(CXX) $(LDFLAGS) -o $@ $^ $(LDLIBS)

build/%.o: src/%.cpp
	@mkdir -p build
	$(CXX) $(CXXFLAGS) -c -o $@ $<

test: lanshare
	bash tests/run.sh

clean:
	rm -rf build lanshare

-include $(OBJECTS:.o=.d)

.PHONY: test clean
